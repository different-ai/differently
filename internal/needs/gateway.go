package needs

import (
	"slices"

	"github.com/different-ai/differently/internal/buckets"
)

// A managed bucket on Azure is a container in a storage account that takes
// no key: only Microsoft Entra ID signs in to it. An application reaches it
// one of two ways, and BucketPath says which.
//
//   - Native Azure Blob Storage, when the chart lists azure-blob in the
//     need's api and the application itself takes the stack identity: a
//     container service attaches it (Container Apps), or on an AKS cluster
//     the application's service account is federated to it
//     (Request.Application). The application is given the account's
//     address and the container, and signs in as the stack identity.
//   - Through an S3 gateway otherwise: Versity Gateway runs beside the
//     application as the stack identity, serves the container over S3 to one
//     access key, and the application is given that key. On a cluster it is
//     a Deployment the stack identity is federated to (Request.Gateway); on
//     a container service it is a service of the platform's own, which the
//     platform attaches the identity to.
//
// On a cluster, Entra Workload ID gives a pod the identity only when the
// pod carries the label azure.workload.identity/use: "true", which only
// the chart sets. The command line reads the chart's rendered pods and
// names the application's service account in Request.Application only
// when every one of them runs as it with that label; with none named the
// bucket stays behind the gateway, which always works.

// The protocols a bucket is given over, as a chart's objectStorage need
// names them in api.
const (
	APIS3        = "s3"
	APIAzureBlob = "azure-blob"
)

// Why a bucket on Azure is reached through a gateway, as diff says it.
const (
	gatewayS3Only   = "the chart speaks S3 only"
	gatewayNoPodsID = "the chart's pods don't take the identity"
)

// GatewayRegion is the region an application signs its S3 requests to the
// gateway with: Versity Gateway's default, which it is started with.
const GatewayRegion = "us-east-1"

// BucketPath is how the application reaches one managed bucket on Azure.
type BucketPath struct {
	// API is what the application is given: azure-blob (native) or s3
	// (through Gateway).
	API string
	// Gateway is the S3 gateway the bucket is served through, nil when the
	// application reaches it natively.
	Gateway *Gateway
	// Why says in a few words which path and why, for diff.
	Why string
}

// Gateway is the container that serves a managed bucket on Azure over S3:
// what a platform runs, whichever it is. The platform makes the access
// key's secret half once and keeps it as a secret (on a cluster, in the
// Secret named Name, under password), gives it to the gateway in
// SecretKeyEnv and to the application as its bucket's secretKey; the access
// key's ID is Name. The gateway reaches its container as the stack
// identity, never with a key.
type Gateway struct {
	// Name is the gateway's name on its platform, the name of its Service
	// and other objects, its Kubernetes service account on a cluster
	// (GatewayAccount), and the ID of its access key: <stack>-<need>.
	Name  string
	Image string
	// Args are the gateway's arguments: its health path and the backend.
	Args []string
	// Port is where it serves S3; HealthPath answers there once it does.
	Port       int
	HealthPath string
	// Env are its variables that are not secrets, in order: the access
	// key's ID, the storage account and its address.
	Env []GatewayEnv
	// SecretKeyEnv is the variable that takes the access key's secret half.
	SecretKeyEnv string
	// Bucket is the container, which the gateway serves as a bucket of the
	// same name. Region and PathStyle are how an application signs to it.
	Bucket    string
	Region    string
	PathStyle bool
}

// GatewayEnv is one variable of the gateway.
type GatewayEnv struct{ Name, Value string }

// BucketPath is how the application reaches the managed bucket of role on
// Azure, given the storage account the recipe names. ok is false for any
// other need or cloud.
func (e *Engine) BucketPath(req Request, role string) (path BucketPath, ok bool) {
	need, found := req.Needs[role]
	if !found || req.Target.Cloud != "azure" || need.Type != ObjectStorage || need.Provider != ProviderManaged {
		return BucketPath{}, false
	}
	account := azureStorageAccountName(req, role)
	return bucketPath(req, role, need, account, "https://"+account+".blob.core.windows.net/"), true
}

func bucketPath(req Request, role string, need Need, account, accountURL string) BucketPath {
	speaksBlob := slices.Contains(need.APIs, APIAzureBlob)
	if nativeBlob(req, need) {
		return BucketPath{API: APIAzureBlob, Why: "native Azure Blob"}
	}
	why := gatewayS3Only
	if speaksBlob {
		why = gatewayNoPodsID
	}
	name := GatewayAccount(req.Stack, role)
	return BucketPath{API: APIS3, Why: "gateway: " + why, Gateway: &Gateway{
		Name:       name,
		Image:      buckets.GatewayImage,
		Args:       []string{"--health", buckets.GatewayHealth, "azure"},
		Port:       buckets.GatewayPort,
		HealthPath: buckets.GatewayHealth,
		Env: []GatewayEnv{
			{buckets.GatewayAccessKeyEnv, name},
			{"AZ_ACCOUNT_NAME", account},
			{"AZ_ENDPOINT", accountURL},
		},
		SecretKeyEnv: buckets.GatewaySecretKeyEnv,
		Bucket:       azureContainerName(role),
		Region:       GatewayRegion,
		PathStyle:    true,
	}}
}

// nativeBlob reports whether a managed bucket on Azure is given to the
// application natively: its chart speaks Azure Blob, and the application
// takes the stack identity itself.
func nativeBlob(req Request, need Need) bool {
	return slices.Contains(need.APIs, APIAzureBlob) && req.appTakesIdentity()
}

// appTakesIdentity reports whether the application's own containers take
// the stack identity on Azure: a container service attaches it, and on a
// cluster the application's service account is federated to it, which the
// command line names only when every pod of the chart may take it.
func (r Request) appTakesIdentity() bool {
	return r.Target.Cloud == "azure" && (r.attaches() || r.Application != nil)
}
