//go:build !js

package workspace

import (
	"context"
	"encoding/base64"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/different-ai/differently/pkg/api"
	"google.golang.org/api/googleapi"
	iam "google.golang.org/api/iamcredentials/v1"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	googlehttp "google.golang.org/api/transport/http"
)

type GCS struct {
	bucket *storage.BucketHandle
	name   string
	prefix string
	signer string
	iam    *iam.Service
}

func NewGCS(ctx context.Context, bucket, prefix, signer string, authOptions ...option.ClientOption) (*GCS, error) {
	options := append([]option.ClientOption{option.WithScopes(iam.CloudPlatformScope)}, authOptions...)
	httpClient, _, err := googlehttp.NewClient(ctx, options...)
	if err != nil {
		return nil, errors.New("cannot configure Google workspace application default credentials")
	}
	httpClient.CheckRedirect = noStorageRedirect
	httpClient.Timeout = 25 * time.Second
	client, err := storage.NewClient(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, errors.New("cannot configure Google workspace storage client")
	}
	identity, err := iam.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		client.Close()
		return nil, errors.New("cannot configure Google workspace signing identity")
	}
	return &GCS{bucket: client.Bucket(bucket), name: bucket, prefix: strings.Trim(prefix, "/") + "/", signer: signer, iam: identity}, nil
}

func gcsError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, storage.ErrObjectNotExist) {
		return ErrMissing
	}
	var response *googleapi.Error
	if errors.As(err, &response) {
		switch response.Code {
		case http.StatusNotFound:
			return ErrMissing
		case http.StatusPreconditionFailed:
			return ErrChanged
		}
	}
	return errStorage
}

func (g *GCS) Get(ctx context.Context, key string, limit int64) ([]byte, string, error) {
	out, err := g.bucket.Object(g.prefix + key).ReadCompressed(true).NewReader(ctx)
	if err != nil {
		return nil, "", gcsError(err)
	}
	defer out.Close()
	if out.Attrs.Generation <= 0 {
		return nil, "", errStorage
	}
	return readObject(out, limit, strconv.FormatInt(out.Attrs.Generation, 10))
}

func (g *GCS) Has(ctx context.Context, key string, size int64) (bool, error) {
	out, err := g.bucket.Object(g.prefix + key).Attrs(ctx)
	if err = gcsError(err); errors.Is(err, ErrMissing) {
		return false, nil
	}
	if err != nil || out.Size != size {
		return false, errStorage
	}
	return true, nil
}

func (g *GCS) Put(ctx context.Context, key string, data []byte, match string) error {
	condition := storage.Conditions{DoesNotExist: true}
	if match != "" {
		generation, err := strconv.ParseInt(match, 10, 64)
		if err != nil || generation <= 0 {
			return errStorage
		}
		condition = storage.Conditions{GenerationMatch: generation}
	}
	object := g.bucket.Object(g.prefix + key).If(condition)
	for attempt := 0; ; attempt++ {
		err := putGCSObject(ctx, object, data)
		var response *googleapi.Error
		if !errors.As(err, &response) || response.Code != http.StatusTooManyRequests || attempt >= 4 {
			return gcsError(err)
		}
		// Conditional writes can be repeated after an explicit throttle.
		// Keep the original generation so a competing writer still wins.
		delay := (time.Second << attempt) + rand.N(250*time.Millisecond)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errStorage
		case <-timer.C:
		}
	}
}

func putGCSObject(ctx context.Context, object *storage.ObjectHandle, data []byte) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	writer := object.NewWriter(ctx)
	writer.ContentType = "application/octet-stream"
	// Workspace objects are bounded. Use one conditional write per object.
	writer.ChunkSize = 0
	if _, err := writer.Write(data); err != nil {
		cancel()
		_ = writer.Close()
		return err
	}
	return writer.Close()
}

func (g *GCS) Delete(ctx context.Context, key string) error {
	err := gcsError(g.bucket.Object(g.prefix + key).Delete(ctx))
	if errors.Is(err, ErrMissing) {
		return nil
	}
	return err
}

func (g *GCS) List(ctx context.Context, prefix string) ([]string, error) {
	objects := g.bucket.Objects(ctx, &storage.Query{Prefix: g.prefix + prefix})
	var keys []string
	for {
		attrs, err := objects.Next()
		switch err {
		case nil:
			keys = append(keys, strings.TrimPrefix(attrs.Name, g.prefix))
		case iterator.Done:
			return keys, nil
		default:
			return nil, errStorage
		}
	}
}

func (g *GCS) Sign(ctx context.Context, method, key string, file api.WorkspaceFile) (api.WorkspaceBlobURL, error) {
	var grant api.WorkspaceBlobURL
	options := storage.SignedURLOptions{
		GoogleAccessID: g.signer, Scheme: storage.SigningSchemeV4,
		Method: method, Expires: time.Now().Add(transferLifetime),
		SignBytes: func(payload []byte) ([]byte, error) {
			const serviceAccounts = "projects/-/serviceAccounts/"
			request := &iam.SignBlobRequest{Payload: base64.StdEncoding.EncodeToString(payload)}
			response, err := g.iam.Projects.ServiceAccounts.SignBlob(serviceAccounts+g.signer, request).Context(ctx).Do()
			if err != nil {
				return nil, errStorage
			}
			return base64.StdEncoding.DecodeString(response.SignedBlob)
		},
	}
	switch method {
	case http.MethodGet:
	case http.MethodPut:
		size := strconv.FormatInt(file.Size, 10)
		options.Headers = []string{"x-goog-if-generation-match:0", "content-length:" + size}
		grant.Headers = map[string]string{"x-goog-if-generation-match": "0", "Content-Length": size}
	default:
		return grant, errStorage
	}
	url, err := storage.SignedURL(g.name, g.prefix+key, &options)
	if err != nil {
		return api.WorkspaceBlobURL{}, errStorage
	}
	grant.URL = url
	return grant, nil
}
