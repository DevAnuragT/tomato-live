FROM golang:1.26.3-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/api cmd/api
COPY internal internal
COPY migrations migrations
RUN find cmd/api internal migrations go.mod go.sum -type f | sort | xargs sha256sum > /api-source.sha256
RUN CGO_ENABLED=0 go build -trimpath -o /api ./cmd/api
FROM alpine:3.23
COPY --from=build /api /usr/local/bin/api
COPY --from=build /api-source.sha256 /api-source.sha256
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/api"]
