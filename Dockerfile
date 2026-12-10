FROM golang:1.24-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /watchdog ./cmd/watchdog

FROM gcr.io/distroless/static:nonroot
COPY --from=build /watchdog /watchdog
EXPOSE 9108
ENTRYPOINT ["/watchdog"]
CMD ["-dex", "io"]
