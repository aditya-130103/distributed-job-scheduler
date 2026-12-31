FROM golang:1.27.5-alpine AS builder

WORKDIR /src/api-service

COPY api-service/go.mod api-service/go.sum ./
COPY executionpolicy/go.mod /src/executionpolicy/go.mod
COPY webhooks/go.mod /src/webhooks/go.mod
COPY servicehealth/go.mod /src/servicehealth/go.mod
COPY storeconfig/go.mod /src/storeconfig/go.mod
RUN go mod download

COPY webhooks /src/webhooks
COPY executionpolicy /src/executionpolicy
COPY servicehealth /src/servicehealth
COPY storeconfig /src/storeconfig
COPY api-service .
RUN GOMEMLIMIT=256MiB GOMAXPROCS=2 go build -p 2 -o api-service . && GOMEMLIMIT=256MiB GOMAXPROCS=2 go build -p 2 -o access-admin ./cmd/access-admin

FROM alpine:3.23

RUN apk upgrade --no-cache && apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app -u 10001 app


WORKDIR /app

COPY --from=builder /src/api-service/api-service /src/api-service/access-admin ./

EXPOSE 3001

USER app

CMD ["./api-service"]
