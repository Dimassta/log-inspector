FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /server ./cmd/server
FROM alpine:3.22
RUN mkdir /uploads && chown 10001 /uploads
COPY --from=build /server /server
USER 10001
ENTRYPOINT ["/server"]
