package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/different-ai/differently/pkg/api"
)

const storageAllocations = "/v1/storage/allocations"

func storagePath(allocation, version string) string {
	path := storageAllocations
	if allocation != "" {
		path += "/" + url.PathEscape(allocation)
	}
	if version != "" {
		path += "/versions/" + url.PathEscape(version)
	}
	return path
}

func storageQuery(path, project string) string {
	if project != "" {
		return path + "?projectId=" + url.QueryEscape(project)
	}
	return path
}

func (c *Client) StoragePools(ctx context.Context) ([]api.StoragePool, error) {
	var out api.List[api.StoragePool]
	err := c.Do(ctx, http.MethodGet, "/v1/storage/pools", nil, &out)
	return out.Items, err
}
func (c *Client) PreviewStorage(ctx context.Context, req api.StoragePlacementRequest) (api.StoragePlacementResult, error) {
	var out api.StoragePlacementResult
	return out, c.Do(ctx, http.MethodPost, "/v1/storage/preview", req, &out)
}
func (c *Client) AllocateStorage(ctx context.Context, req api.StorageCreateRequest, key string) (api.StorageAllocation, error) {
	var out api.StorageAllocation
	return out, c.Do(ctx, http.MethodPost, storageAllocations, req, &out, http.Header{"Idempotency-Key": {key}})
}
func (c *Client) GetStorage(ctx context.Context, project, id string) (api.StorageAllocation, error) {
	var out api.StorageAllocation
	return out, c.Do(ctx, http.MethodGet, storageQuery(storagePath(id, ""), project), nil, &out)
}
func (c *Client) BeginStorageVersion(ctx context.Context, project, id, key string, req api.StorageVersionRequest) (api.StorageVersion, error) {
	var out api.StorageVersion
	return out, c.Do(ctx, http.MethodPost, storageQuery(storagePath(id, "")+"/versions", project), req, &out, http.Header{"Idempotency-Key": {key}})
}
func (c *Client) UploadStorageFile(ctx context.Context, project, id, version string, index int, data []byte) error {
	path := storagePath(id, version) + fmt.Sprintf("/files/%d", index)
	return c.Do(ctx, http.MethodPut, storageQuery(path, project), data, nil)
}
func (c *Client) CommitStorageVersion(ctx context.Context, project, id, version, key string) (api.StorageVersion, error) {
	var out api.StorageVersion
	return out, c.Do(ctx, http.MethodPost, storageQuery(storagePath(id, version)+"/commit", project), nil, &out, http.Header{"Idempotency-Key": {key}})
}
func (c *Client) DownloadStorageFile(ctx context.Context, project, id, version string, index int, copy string) ([]byte, error) {
	path := storagePath(id, version) + fmt.Sprintf("/files/%d", index)
	q := url.Values{}
	if project != "" {
		q.Set("projectId", project)
	}
	if copy != "" {
		q.Set("copy", copy)
	}
	if len(q) != 0 {
		path += "?" + q.Encode()
	}
	var out []byte
	return out, c.Do(ctx, http.MethodGet, path, nil, &out)
}
