package needs

// Object storage on Azure: refused, with what to do instead.
//
// Reviewed 2026-12-07 against Microsoft Learn: the Blob Storage
// introduction, the storage account feature-support tables, the SFTP and
// NFS 3.0 pages, "Compare storage services on Azure and AWS" and the guide
// to migrating storage from AWS. Blob Storage accepts its own REST API (and
// the SDKs and CLI over it), SFTP and NFS 3.0; it authorizes with Entra ID,
// a shared key or a SAS, never an AWS signature. No page documents an S3
// endpoint or an S3 gateway, generally available or in preview. For S3
// workloads Microsoft documents moving the data (Storage Mover, AzCopy, Data
// Factory) and using Azure's own API, not a compatibility layer.
//
// A gateway in front of a storage account would be Differently's to run,
// patch and answer for, with no standard to hold it to, so none is bundled.
// An application that speaks S3 on Azure uses a service that speaks S3.

func init() {
	declines = append(declines,
		decline{
			need:   ObjectStorage,
			cloud:  "azure",
			access: AccessKeys,
			why:    "Azure Blob Storage does not speak the S3 protocol, and Azure documents no S3 endpoint or gateway for it, so Differently makes no bucket on Azure that is reached with a key over S3.",
			fix:    "Use `existing:` with an S3-compatible service you already have: its endpoint, bucket and two key references (Amazon S3, Cloud Storage with an HMAC key, or one you run). To try the application out, the evaluation profile runs one in the cluster (`provider: container`).",
		},
		decline{
			need:   ObjectStorage,
			cloud:  "azure",
			access: AccessIdentity,
			why:    "Differently does not yet grant a Blob Storage container to the application's identity on Azure (Microsoft Entra Workload ID), so it makes no bucket there for an application that reaches it with identity.",
			fix:    "Deploy the stack to a target on Google Cloud for now. An application that also signs with a key over S3 can say `access: keys` for this need in its chart's stack.yaml, and use a bucket you already have (`existing:`).",
		})
}
