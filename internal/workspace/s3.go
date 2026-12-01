package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/different-ai/differently/pkg/api"
)

var (
	ErrMissing = errors.New("workspace object missing")
	ErrChanged = errors.New("workspace object changed concurrently")
	errStorage = api.Errorf(api.CodeProviderUnavailable, "workspace storage is unavailable")
)

// Objects is the S3 subset used by workspace metadata and content.
type Objects interface {
	Get(context.Context, string, int64) ([]byte, string, error)
	Has(context.Context, string, int64) (bool, error)
	Put(context.Context, string, []byte, string) error
	Delete(context.Context, string) error
	List(context.Context, string) ([]string, error)
	Sign(context.Context, string, string, api.WorkspaceFile) (api.WorkspaceBlobURL, error)
}

type S3 struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
	prefix  string
}

func NewS3(endpoint, region, bucket, prefix, access, secret string) *S3 {
	client := s3.New(s3.Options{
		BaseEndpoint: aws.String(endpoint), Region: region, UsePathStyle: true,
		Credentials:                credentials.NewStaticCredentialsProvider(access, secret, ""),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		HTTPClient:                 &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	})
	return &S3{client: client, presign: s3.NewPresignClient(client), bucket: bucket, prefix: strings.Trim(prefix, "/") + "/"}
}

func storageError(err error) error {
	if err == nil {
		return nil
	}
	var response *smithyhttp.ResponseError
	if errors.As(err, &response) {
		switch response.HTTPStatusCode() {
		case 404:
			return ErrMissing
		case 409, 412:
			return ErrChanged
		}
	}
	return errStorage
}

func (s *S3) Get(ctx context.Context, key string, limit int64) ([]byte, string, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key)})
	if err != nil {
		return nil, "", storageError(err)
	}
	defer out.Body.Close()
	data, err := io.ReadAll(io.LimitReader(out.Body, limit+1))
	if err != nil || int64(len(data)) > limit || out.ETag == nil {
		return nil, "", errStorage
	}
	return data, *out.ETag, nil
}

func (s *S3) Has(ctx context.Context, key string, size int64) (bool, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key)})
	switch storageError(err) {
	case ErrMissing:
		return false, nil
	case nil:
		if out.ContentLength == nil || *out.ContentLength != size {
			return false, errStorage
		}
		return true, nil
	default:
		return false, errStorage
	}
}

// Put with an empty match is create-only. A stored ETag replaces it with CAS.
func (s *S3) Put(ctx context.Context, key string, data []byte, match string) error {
	in := &s3.PutObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key), Body: bytes.NewReader(data)}
	if match == "" {
		in.IfNoneMatch = aws.String("*")
	} else {
		in.IfMatch = &match
	}
	_, err := s.client.PutObject(ctx, in)
	return storageError(err)
}

func (s *S3) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key)})
	return storageError(err)
}

func (s *S3) List(ctx context.Context, prefix string) ([]string, error) {
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: aws.String(s.prefix + prefix)})
	var keys []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, storageError(err)
		}
		for _, item := range page.Contents {
			keys = append(keys, strings.TrimPrefix(aws.ToString(item.Key), s.prefix))
		}
	}
	return keys, nil
}

func (s *S3) Sign(ctx context.Context, method, key string, file api.WorkspaceFile) (api.WorkspaceBlobURL, error) {
	path := s.prefix + key
	expiry := func(o *s3.PresignOptions) { o.Expires = 5 * time.Minute }
	var result api.WorkspaceBlobURL
	switch method {
	case http.MethodGet:
		p, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &path}, expiry)
		if err != nil {
			return result, errStorage
		}
		result.URL = p.URL
	case http.MethodPut:
		decoded, err := hex.DecodeString(file.SHA256)
		if err != nil || len(decoded) != 32 {
			return result, errStorage
		}
		checksum := base64.StdEncoding.EncodeToString(decoded)
		p, err := s.presign.PresignPutObject(ctx, &s3.PutObjectInput{
			Bucket: &s.bucket, Key: &path, IfNoneMatch: aws.String("*"),
			ContentLength: &file.Size, ChecksumSHA256: &checksum,
		}, expiry)
		if err != nil {
			return result, errStorage
		}
		result.URL = p.URL
		result.Headers = make(map[string]string)
		for name := range p.SignedHeader {
			if !strings.EqualFold(name, "host") {
				result.Headers[name] = p.SignedHeader.Get(name)
			}
		}
	default:
		return result, errStorage
	}
	return result, nil
}
