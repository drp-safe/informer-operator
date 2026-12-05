# syntax=docker/dockerfile:1
# Image multi-architecture : le compilateur tourne sur l'architecture de la
# machine de build (BUILDPLATFORM) et produit le binaire de la cible
# (TARGETOS/TARGETARCH, fournis par buildx) ; pas d'émulation pour compiler.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS
ARG TARGETARCH
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /app/manager ./cmd/manager

FROM alpine:3.22
WORKDIR /app
# apk upgrade : correctifs de sécurité publiés depuis la construction de l'image de base.
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates
COPY --from=builder /app/manager /app/manager

# Utilisateur non-root (convention des dépôts : jamais de conteneur en root).
RUN addgroup -g 1001 -S appuser 2>/dev/null; adduser -u 1001 -S -G root appuser 2>/dev/null \
    || adduser -D -u 1001 appuser
RUN chown -R appuser /app
USER appuser

ENTRYPOINT ["/app/manager"]
