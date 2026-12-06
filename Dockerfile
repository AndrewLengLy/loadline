# Static binary in an empty image. Build the binary first (CI and `make image`
# do this), so the image has no shell, no package manager and no Go toolchain:
#   CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o dist/loadline .
#   cp /etc/ssl/certs/ca-certificates.crt dist/
#   docker build -t loadline .
FROM scratch
COPY dist/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY dist/loadline /loadline
USER 65534:65534
ENTRYPOINT ["/loadline"]
