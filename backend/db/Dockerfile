FROM golang:1.27.5-alpine AS builder

WORKDIR /src/db

COPY db/go.mod db/go.sum ./
COPY storeconfig/go.mod /src/storeconfig/go.mod
RUN go mod download

COPY storeconfig /src/storeconfig
COPY db .
RUN GOMEMLIMIT=256MiB GOMAXPROCS=2 go build -p 2 -o db .

FROM alpine:3.23

RUN apk upgrade --no-cache && apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app -u 10001 app

WORKDIR /app
COPY --from=builder /src/db/db .
COPY db/migrations ./migrations

USER app

CMD ["./db"]
