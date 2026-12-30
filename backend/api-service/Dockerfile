FROM golang:1.25-alpine AS builder

WORKDIR /src/api-service

COPY api-service/go.mod api-service/go.sum ./
COPY executionpolicy/go.mod /src/executionpolicy/go.mod
COPY webhooks/go.mod /src/webhooks/go.mod
RUN go mod download

COPY webhooks /src/webhooks
COPY executionpolicy /src/executionpolicy
COPY api-service .
RUN go build -o api-service . && go build -o access-admin ./cmd/access-admin

FROM alpine:3.20

RUN apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app -u 10001 app


WORKDIR /app

COPY --from=builder /src/api-service/api-service /src/api-service/access-admin ./

EXPOSE 3001

USER app

CMD ["./api-service"]
