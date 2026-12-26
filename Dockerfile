# Mileage Log module image.
#
# Build stage: Ubuntu 26.04 with the official Go tarball from go.dev/dl, checksum pinned.
# Final stage: scratch, holding the CA certificates, the time zone data, an empty /tmp,
# the module binary and the copyright files of the two packages whose data ships.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS build

ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb

RUN set -eux; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get update; \
    apt-get upgrade -y; \
    apt-get install -y --no-install-recommends ca-certificates curl tzdata; \
    rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    arch="$(dpkg --print-architecture)"; \
    case "$arch" in \
      amd64) sum="$GO_SHA256_AMD64" ;; \
      arm64) sum="$GO_SHA256_ARM64" ;; \
      *) echo "no pinned Go checksum for $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz"; \
    echo "${sum}  /tmp/go.tar.gz" | sha256sum -c -; \
    tar -C /usr/local -xzf /tmp/go.tar.gz; \
    rm /tmp/go.tar.gz

ENV PATH=/usr/local/go/bin:$PATH \
    GOTOOLCHAIN=local

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/mileage-log ./cmd/mileage-log

# What the final image holds besides the binary, laid out as it will sit there: /tmp
# empty with mode 1777, and the copyright files for the certificates and the zone data.
RUN set -eux; \
    mkdir -p /out/root/tmp /out/root/usr/share/doc/ca-certificates /out/root/usr/share/doc/tzdata; \
    chmod 1777 /out/root/tmp; \
    cp /usr/share/doc/ca-certificates/copyright /out/root/usr/share/doc/ca-certificates/copyright; \
    cp /usr/share/doc/tzdata/copyright /out/root/usr/share/doc/tzdata/copyright

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=build /out/root/ /
COPY --from=build /out/mileage-log /mileage-log
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/mileage-log", "serve"]
