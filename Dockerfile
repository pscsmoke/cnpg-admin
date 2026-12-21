# Builds cnpg-admin into a small non-root image, for team mode
# (deploy/team-mode). The web frontend is already built into internal/web/dist.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/pscsmoke/cnpg-admin/internal/cli.Version=${VERSION}" -o /cnpg-admin ./cmd/cnpg-admin

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /cnpg-admin /cnpg-admin
USER nonroot
ENTRYPOINT ["/cnpg-admin"]
