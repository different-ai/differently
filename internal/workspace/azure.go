package workspace

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	"github.com/different-ai/differently/pkg/api"
)

const transferLifetime = 5 * time.Minute

type Azure struct {
	client    *azblob.Client
	container string
	prefix    string

	mu         sync.Mutex
	delegation *sas.UserDelegationCredential
	validUntil time.Time
}

func NewAzure(endpoint, container, prefix, identity string) (*Azure, error) {
	var cred azcore.TokenCredential
	var err error
	switch identity {
	case "workload":
		cred, err = azidentity.NewWorkloadIdentityCredential(nil)
	default:
		cred, err = azidentity.NewDefaultAzureCredential(nil)
	}
	if err != nil {
		return nil, errors.New("cannot configure Azure workspace identity")
	}
	client, err := azblob.NewClient(endpoint, cred, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: storageHTTPClient()},
	})
	if err != nil {
		return nil, errors.New("cannot configure Azure workspace storage client")
	}
	return &Azure{client: client, container: container, prefix: strings.Trim(prefix, "/") + "/"}, nil
}

func (a *Azure) object(key string) *blob.Client {
	return a.client.ServiceClient().NewContainerClient(a.container).NewBlobClient(a.prefix + key)
}

func azureError(err error) error {
	if err == nil {
		return nil
	}
	var response *azcore.ResponseError
	if errors.As(err, &response) {
		switch {
		case response.StatusCode == http.StatusNotFound:
			return ErrMissing
		case response.StatusCode == http.StatusPreconditionFailed || response.ErrorCode == "BlobAlreadyExists":
			return ErrChanged
		}
	}
	return errStorage
}

func (a *Azure) Get(ctx context.Context, key string, limit int64) ([]byte, string, error) {
	out, err := a.object(key).DownloadStream(ctx, nil)
	if err != nil {
		return nil, "", azureError(err)
	}
	defer out.Body.Close()
	if out.ETag == nil {
		return nil, "", errStorage
	}
	return readObject(out.Body, limit, string(*out.ETag))
}

func (a *Azure) Has(ctx context.Context, key string, size int64) (bool, error) {
	out, err := a.object(key).GetProperties(ctx, nil)
	if err = azureError(err); errors.Is(err, ErrMissing) {
		return false, nil
	}
	if err != nil || out.ContentLength == nil || *out.ContentLength != size {
		return false, errStorage
	}
	return true, nil
}

func (a *Azure) Put(ctx context.Context, key string, data []byte, match string) error {
	conditions := &blob.ModifiedAccessConditions{IfNoneMatch: to.Ptr(azcore.ETagAny)}
	if match != "" {
		conditions = &blob.ModifiedAccessConditions{IfMatch: to.Ptr(azcore.ETag(match))}
	}
	_, err := a.client.UploadBuffer(ctx, a.container, a.prefix+key, data, &azblob.UploadBufferOptions{
		AccessConditions: &azblob.AccessConditions{ModifiedAccessConditions: conditions},
	})
	return azureError(err)
}

func (a *Azure) Delete(ctx context.Context, key string) error {
	_, err := a.object(key).Delete(ctx, nil)
	if errors.Is(azureError(err), ErrMissing) {
		return nil
	}
	return azureError(err)
}

func (a *Azure) List(ctx context.Context, prefix string) ([]string, error) {
	pager := a.client.NewListBlobsFlatPager(a.container, &azblob.ListBlobsFlatOptions{Prefix: to.Ptr(a.prefix + prefix)})
	var keys []string
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil || page.Segment == nil {
			return nil, errStorage
		}
		for _, item := range page.Segment.BlobItems {
			if item.Name != nil {
				keys = append(keys, strings.TrimPrefix(*item.Name, a.prefix))
			}
		}
	}
	return keys, nil
}

func (a *Azure) delegationKey(ctx context.Context, expires time.Time) (*sas.UserDelegationCredential, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.delegation != nil && a.validUntil.After(expires.Add(time.Minute)) {
		return a.delegation, nil
	}
	now := time.Now().UTC()
	until := now.Add(time.Hour)
	key, err := a.client.ServiceClient().GetUserDelegationCredential(ctx, service.KeyInfo{
		Start:  to.Ptr(now.Add(-5 * time.Minute).Format(sas.TimeFormat)),
		Expiry: to.Ptr(until.Format(sas.TimeFormat)),
	}, nil)
	if err != nil {
		return nil, errStorage
	}
	a.delegation, a.validUntil = key, until
	return key, nil
}

func (a *Azure) Sign(ctx context.Context, method, key string, _ api.WorkspaceFile) (api.WorkspaceBlobURL, error) {
	var grant api.WorkspaceBlobURL
	permissions := sas.BlobPermissions{}
	switch method {
	case http.MethodGet:
		permissions.Read = true
	case http.MethodPut:
		permissions.Create = true
		grant.Headers = map[string]string{"x-ms-blob-type": "BlockBlob", "If-None-Match": "*"}
	default:
		return grant, errStorage
	}
	expires := time.Now().UTC().Add(transferLifetime)
	delegation, err := a.delegationKey(ctx, expires)
	if err != nil {
		return api.WorkspaceBlobURL{}, err
	}
	query, err := (sas.BlobSignatureValues{
		Protocol: sas.ProtocolHTTPS, ExpiryTime: expires, Permissions: permissions.String(),
		ContainerName: a.container, BlobName: a.prefix + key,
	}).SignWithUserDelegation(delegation)
	if err != nil {
		return api.WorkspaceBlobURL{}, errStorage
	}
	grant.URL = a.object(key).URL() + "?" + query.Encode()
	return grant, nil
}
