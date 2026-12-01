FROM golang:1.26.11-bookworm AS build-stage

WORKDIR /app

COPY . ./
RUN go mod download

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o vke-application ./cmd/api

# The release image starts from nothing and gets only the binary, the files it reads, and the CA bundle
# that outbound HTTPS is verified against. It has no shell and no other program.
FROM scratch AS build-release-stage

WORKDIR /

COPY --from=build-stage /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build-stage /app/vke-application /vke-application
COPY --from=build-stage /app/locale /locale
COPY --from=build-stage /app/scripts/rke2-init-sh.tpl  /scripts/rke2-init-sh.tpl

EXPOSE 80


ENTRYPOINT ["/vke-application"]