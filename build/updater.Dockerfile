# The updater a stack's CronJob runs in its cluster (docs/stacks/updates.md):
# the differently CLI with Helm and kubectl, as a user that is not root.
FROM --platform=$BUILDPLATFORM golang:1.26.11-bookworm AS build
ARG TARGETOS TARGETARCH VERSION=0.1.0-dev COMMIT=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/different-ai/differently/internal/version.Version=${VERSION} -X github.com/different-ai/differently/internal/version.Commit=${COMMIT}" \
      -o /out/differently ./cmd/differently

# Helm and kubectl from their publishers, each checked against the sha256
# its publisher gives beside it.
FROM --platform=$BUILDPLATFORM alpine:3.25 AS tools
ARG TARGETOS TARGETARCH HELM_VERSION=v4.2.3 KUBECTL_VERSION=v1.37.0
RUN apk add --no-cache curl
WORKDIR /tools
RUN set -eu; \
    curl -fsSLo helm.tgz "https://get.helm.sh/helm-${HELM_VERSION}-${TARGETOS}-${TARGETARCH}.tar.gz"; \
    echo "$(curl -fsSL "https://get.helm.sh/helm-${HELM_VERSION}-${TARGETOS}-${TARGETARCH}.tar.gz.sha256sum" | cut -d' ' -f1)  helm.tgz" | sha256sum -c -; \
    tar -xzf helm.tgz "${TARGETOS}-${TARGETARCH}/helm"; mv "${TARGETOS}-${TARGETARCH}/helm" helm; \
    curl -fsSLo kubectl "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/${TARGETOS}/${TARGETARCH}/kubectl"; \
    echo "$(curl -fsSL "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/${TARGETOS}/${TARGETARCH}/kubectl.sha256")  kubectl" | sha256sum -c -; \
    chmod 0755 helm kubectl

FROM alpine:3.25 AS updater
RUN apk add --no-cache ca-certificates && adduser -D -u 65532 -g 65532 nonroot
COPY --from=build /out/differently /usr/local/bin/differently
COPY --from=tools /tools/helm /tools/kubectl /usr/local/bin/
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/differently"]

# A stack whose managed needs are on a cloud is updated by an image that
# also holds that cloud's CLI, published as <version>-aws, -gcp and -azure
# (build one with --target aws). The pod takes the identity apply gave its
# service account through the cloud's workload identity.

# AWS: the AWS CLI v2 from Alpine, which reads EKS Pod Identity's
# credentials from the agent on the node.
FROM updater AS aws
USER root
RUN apk add --no-cache aws-cli
USER 65532:65532

# Google Cloud: Google's own gcloud image, which takes Workload Identity
# Federation for GKE from the GKE metadata server.
FROM gcr.io/google.com/cloudsdktool/google-cloud-cli:594.0.1-alpine AS gcp
COPY --from=build /out/differently /usr/local/bin/differently
COPY --from=tools /tools/helm /tools/kubectl /usr/local/bin/
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/differently"]

# Azure: Microsoft's own Azure CLI image. The updater signs it in with the
# token Microsoft Entra Workload ID projects into the pod.
FROM mcr.microsoft.com/azure-cli:2.94.0 AS azure
COPY --from=build /out/differently /usr/local/bin/differently
COPY --from=tools /tools/helm /tools/kubectl /usr/local/bin/
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/differently"]

# Without --target: the updater with no cloud CLI.
FROM updater
