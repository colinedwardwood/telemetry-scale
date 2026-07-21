# Multi-arch: docker buildx build --platform linux/amd64,linux/arm64 -t telemetry-scale .
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -o /out/telemetry-scale ./cmd/telemetry-scale

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/telemetry-scale /telemetry-scale
COPY config.example.yaml /config.example.yaml
EXPOSE 4318 4317 12355
ENTRYPOINT ["/telemetry-scale"]
CMD ["-config", "/config.example.yaml"]
