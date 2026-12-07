// Package buckets holds the rules every bucket Differently makes follows,
// whichever part makes it: a stack's objectStorage need (internal/needs,
// through Terraform) or the server's workspace storage (internal/cloudadmin,
// through the cloud CLIs). Both read these values, so a bucket made one way
// is not kept differently from one made the other way.
package buckets

const (
	// DefaultRecoveryDays is how long a new bucket keeps deleted and
	// overwritten objects when nobody chose: soft delete on Cloud Storage
	// and Azure, old versions on S3. Seven days is Cloud Storage's own
	// default, and its shortest soft delete that is not off.
	DefaultRecoveryDays = 7

	// UnfinishedUploadDays is when a multipart upload that was started and
	// never finished is removed. Its parts are billed and never listed.
	UnfinishedUploadDays = 7

	// GCSObjectRole is the role an identity gets on one Cloud Storage bucket
	// to list, read, write and delete its objects and multipart uploads, and
	// nothing on the bucket itself.
	GCSObjectRole = "roles/storage.objectUser"

	// GCSSoftDeleteMin and GCSSoftDeleteMax bound Cloud Storage's soft delete
	// in days; 0 turns it off.
	GCSSoftDeleteMin = 7
	GCSSoftDeleteMax = 90
)

// GCSSoftDeleteAllowed reports whether Cloud Storage accepts days as a
// bucket's soft delete duration: 0 (off) or 7 to 90.
func GCSSoftDeleteAllowed(days int) bool {
	return days == 0 || (days >= GCSSoftDeleteMin && days <= GCSSoftDeleteMax)
}
