package workspace

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/different-ai/differently/pkg/api"
)

const transferLifetime = 5 * time.Minute

var (
	ErrMissing = errors.New("workspace object missing")
	ErrChanged = errors.New("workspace object changed concurrently")
	errStorage = api.Errorf(api.CodeProviderUnavailable, "workspace storage is unavailable")
)

// Objects is the storage contract for workspace metadata and content.
type Objects interface {
	Get(context.Context, string, int64) ([]byte, string, error)
	Has(context.Context, string, int64) (bool, error)
	Put(context.Context, string, []byte, string) error
	Delete(context.Context, string) error
	List(context.Context, string) ([]string, error)
	Sign(context.Context, string, string, api.WorkspaceFile) (api.WorkspaceBlobURL, error)
}

func readObject(body io.Reader, limit int64, version string) ([]byte, string, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, "", errStorage
	}
	return data, version, nil
}

func storageHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       25 * time.Second,
		CheckRedirect: noStorageRedirect,
	}
}

func noStorageRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}
