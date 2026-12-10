//go:build !js

package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/different-ai/differently/pkg/api"
)

type S3 struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
	prefix  string
}

// NewS3 uses static keys. An empty endpoint selects Amazon S3 in the region.
func NewS3(endpoint, region, bucket, prefix, access, secret string) *S3 {
	return newS3(endpoint, region, bucket, prefix, credentials.NewStaticCredentialsProvider(access, secret, ""))
}

// NewAWSS3 uses the AWS SDK's default credential chain: environment, shared
// configuration, EKS Pod Identity or IRSA web identity, and the instance role.
// Temporary credentials are renewed well before they expire, so a presigned
// URL always outlives its transfer window.
func NewAWSS3(ctx context.Context, endpoint, region, bucket, prefix string) (*S3, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region),
		awsconfig.WithCredentialsCacheOptions(func(o *aws.CredentialsCacheOptions) { o.ExpiryWindow = 2 * transferLifetime }))
	if err != nil || cfg.Credentials == nil {
		return nil, errors.New("cannot load AWS credentials for workspace storage")
	}
	return newS3(endpoint, region, bucket, prefix, cfg.Credentials), nil
}

func newS3(endpoint, region, bucket, prefix string, creds aws.CredentialsProvider) *S3 {
	options := s3.Options{
		Region: region, Credentials: creds,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		HTTPClient:                 storageHTTPClient(),
	}
	// S3-compatible services are addressed by path; Amazon S3 by virtual host.
	if endpoint != "" {
		options.BaseEndpoint, options.UsePathStyle = aws.String(endpoint), true
	}
	client := s3.New(options)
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
	if out.ETag == nil {
		return nil, "", errStorage
	}
	return readObject(out.Body, limit, *out.ETag)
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
	expiry := func(o *s3.PresignOptions) { o.Expires = transferLifetime }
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
