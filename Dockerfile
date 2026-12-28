FROM golang:1.26.12-bookworm AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64
COPY go.mod go.sum ./
# Optional extra CA bundle for a build behind a TLS proxy. Never copy it into the image.
RUN --mount=type=secret,id=build-ca \
    if [ -f /run/secrets/build-ca ]; then export SSL_CERT_FILE=/run/secrets/build-ca; fi && \
    go mod download && go mod verify
COPY cmd/ cmd/
COPY internal/ internal/
RUN go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w" -o /out/hf-model-manager ./cmd/hf-model-manager

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/ludahomelab/hf-model-manager"
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/hf-model-manager /hf-model-manager
ENV PUID=99 PGID=100 UMASK=0002 TZ=Etc/UTC
EXPOSE 18473
ENTRYPOINT ["/hf-model-manager", "container"]
