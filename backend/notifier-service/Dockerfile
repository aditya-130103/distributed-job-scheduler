FROM golang:1.27.5-alpine AS builder

WORKDIR /src/notifier-service

COPY notifier-service/go.mod notifier-service/go.sum ./
COPY executionpolicy/go.mod /src/executionpolicy/go.mod
COPY circuitbreaker/go.mod /src/circuitbreaker/go.mod
COPY webhooks/go.mod /src/webhooks/go.mod
COPY servicehealth/go.mod /src/servicehealth/go.mod
COPY storeconfig/go.mod /src/storeconfig/go.mod
RUN go mod download

COPY webhooks /src/webhooks
COPY executionpolicy /src/executionpolicy
COPY circuitbreaker /src/circuitbreaker
COPY servicehealth /src/servicehealth
COPY storeconfig /src/storeconfig
COPY notifier-service .
RUN GOMEMLIMIT=256MiB GOMAXPROCS=2 go build -p 2 -o notifier-service .

FROM alpine:3.23

RUN apk upgrade --no-cache && apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app -u 10001 app


COPY --from=builder /src/notifier-service/notifier-service .

USER app

CMD ["./notifier-service"]
