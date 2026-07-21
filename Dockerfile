FROM golang:1.23 AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /out/telemetry-scale ./cmd/telemetry-scale

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/telemetry-scale /telemetry-scale
COPY config.example.yaml /config.example.yaml
EXPOSE 4318 4317
ENTRYPOINT ["/telemetry-scale"]
CMD ["-config", "/config.example.yaml"]

