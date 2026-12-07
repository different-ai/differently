package needs

// Object storage on Azure: refused until the gateway is built, with what to
// do meanwhile.
//
// Azure Blob Storage does not speak the S3 protocol (Microsoft Learn, read
// 2026-12-07: the Blob Storage introduction, the storage account
// feature-support tables, the SFTP and NFS 3.0 pages, "Compare storage
// services on Azure and AWS" and the guide to migrating storage from AWS
// document Blob Storage's own REST API, SFTP and NFS 3.0, and no S3
// endpoint or gateway). The way decided on 2026-12-02 is a storage account
// and a container with an S3 gateway, Versity Gateway, that Differently
// runs beside the stack: S3 towards the application, Azure Blob towards
// the account with the stack identity, reachable from inside only, keeping
// no data of its own. It is the next change; until then a managed bucket
// on Azure is refused.

func init() {
	declines = append(declines, decline{
		need:  ObjectStorage,
		cloud: "azure",
		why:   "Azure Blob Storage does not speak the S3 protocol, and the S3 gateway Differently will run in front of a storage account for it is not built yet, so Differently makes no bucket on Azure yet.",
		fix:   "Use `existing:` with an S3-compatible service you already have: its endpoint, bucket and two key references (Amazon S3, Cloud Storage with an HMAC key, or one you run). To try the application out, the evaluation profile runs one in the cluster (`provider: container`).",
	})
}
