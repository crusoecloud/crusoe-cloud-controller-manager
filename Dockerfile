# GitLab CI builds the binary with the repository's pinned Go toolchain.
# Dockerfile.goreleaser continues to serve the separate public release workflow.
FROM alpine:3.23.7

ARG TARGETOS=linux
ARG TARGETARCH=amd64

COPY bin/${TARGETOS}-${TARGETARCH}/crusoe-cloud-controller-manager /usr/local/go/bin/crusoe-cloud-controller-manager

ENTRYPOINT ["/usr/local/go/bin/crusoe-cloud-controller-manager"]
