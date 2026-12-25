FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod *.go ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -tags timetzdata -o /alertmanager-line .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /alertmanager-line /alertmanager-line
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s CMD ["/alertmanager-line", "healthcheck"]
ENTRYPOINT ["/alertmanager-line"]
