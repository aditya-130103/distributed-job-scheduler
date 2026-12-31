FROM golang:1.25-alpine AS builder

WORKDIR /src/notifier-service

COPY notifier-service/go.mod notifier-service/go.sum ./
COPY executionpolicy/go.mod /src/executionpolicy/go.mod
COPY circuitbreaker/go.mod /src/circuitbreaker/go.mod
COPY webhooks/go.mod /src/webhooks/go.mod
COPY servicehealth/go.mod /src/servicehealth/go.mod
RUN go mod download

COPY webhooks /src/webhooks
COPY executionpolicy /src/executionpolicy
COPY circuitbreaker /src/circuitbreaker
COPY servicehealth /src/servicehealth
COPY notifier-service .
RUN go build -o notifier-service .

FROM alpine:3.20

RUN apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app -u 10001 app


COPY --from=builder /src/notifier-service/notifier-service .

USER app

CMD ["./notifier-service"]
