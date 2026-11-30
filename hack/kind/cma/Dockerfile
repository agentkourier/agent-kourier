# The CMA tier's fake Managed Agents API (addons/cma/cmd/fakecma). run.sh cross-compiles it on the host (GOOS=linux
# CGO_ENABLED=0) and builds with a directory holding only the binary as the context. RUNTIME_IMAGE is the digest-pinned
# distroless static image in hack/kind/lib.sh, passed as a build argument; it has no default, so a build that forgets it
# fails. The image is agent-kourier-e2e/fakecma:dev, which nothing pushes.
ARG RUNTIME_IMAGE
FROM ${RUNTIME_IMAGE}
COPY fakecma /fakecma
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/fakecma"]
