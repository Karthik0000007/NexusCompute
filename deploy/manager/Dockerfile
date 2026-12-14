# The manager binary is cross-compiled on the host (make image) and only
# copied here: building inside Docker would download every module again
# and needs more memory than this laptop can spare next to kind.
FROM gcr.io/distroless/static:nonroot
COPY bin/linux/manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]
