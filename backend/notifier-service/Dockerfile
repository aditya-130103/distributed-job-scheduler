FROM golang:1.25-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -o notifier-service .

FROM alpine:3.20

RUN apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app -u 10001 app


COPY --from=builder /app/notifier-service .

USER app

CMD ["./notifier-service"]
