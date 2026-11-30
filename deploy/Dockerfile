# Payments API image. Built locally by the gate and by Compose; GitHub Actions
# stay disabled. Image tags are pinned to patch versions (docs/platform-versions.md).
FROM golang:1.27.4-alpine AS build
WORKDIR /src
ENV GOTOOLCHAIN=local CGO_ENABLED=0
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY api ./api
COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -ldflags="-s -w" -o /out/payments ./cmd/payments

FROM alpine:3.24.1
# Apply published Alpine security fixes that postdate the base tag; the
# Trivy gate stage fails the build on any remaining HIGH/CRITICAL finding.
RUN apk upgrade --no-cache \
    && apk add --no-cache ca-certificates \
    && adduser -D -H -u 10001 payments
USER 10001:10001
WORKDIR /app
COPY --from=build /out/payments /app/payments
EXPOSE 18080
ENTRYPOINT ["/app/payments"]
CMD ["serve"]
