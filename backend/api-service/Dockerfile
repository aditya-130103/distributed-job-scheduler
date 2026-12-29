FROM golang:1.25-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -o api-service . && go build -o access-admin ./cmd/access-admin

FROM alpine:3.20

RUN apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app -u 10001 app


WORKDIR /app

COPY --from=builder /app/api-service /app/access-admin ./

EXPOSE 3001

USER app

CMD ["./api-service"]
