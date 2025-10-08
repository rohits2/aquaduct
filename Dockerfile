FROM docker.io/golang:1.25.1-alpine AS builder
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY api/ ./api/
COPY cmd/ ./cmd/
COPY ddns/ ./ddns/
COPY frp/ ./frp/
COPY internal/ ./internal/
COPY probe/ ./probe/
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o /out/aquaduct ./main.go

FROM scratch
# copy CA certs so TLS (if used) works inside the tiny final image
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/aquaduct /usr/local/bin/aquaduct
COPY frp_bin/frpc /frp_bin/frpc
COPY frp_bin/frps /frp_bin/frps

ENTRYPOINT ["/usr/local/bin/aquaduct"]
CMD ["--help"]