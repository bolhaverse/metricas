# --- build -------------------------------------------------------------------
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.* VERSION ./
RUN go mod download
COPY *.go CHANGELOG.md queries.json ./
COPY internal ./internal
COPY templates ./templates
COPY assets ./assets
ARG BUILD=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.build=${BUILD}" -o /metricas . && mkdir /data

# --- runtime -----------------------------------------------------------------
# distroless static: no shell, ca-certs and a nonroot user.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /metricas /metricas
# /data owned by the app user, so a fresh named volume (seeded from the image) is writable
COPY --from=build --chown=65532:65532 /data /data
USER 65532:65532
EXPOSE 8080
# -healthcheck follows METRICAS_LISTEN, so changing the port keeps the check right.
HEALTHCHECK --interval=30s --timeout=3s --retries=3 CMD ["/metricas", "-healthcheck"]
ENTRYPOINT ["/metricas"]
