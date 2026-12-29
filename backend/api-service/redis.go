package main

import (
	"fmt"
	"os"
	"time"

	redis "github.com/redis/go-redis/v9"
)

var redisClient *redis.Client

func initRedis() {
	redisHost := os.Getenv("REDIS_HOST")
	redisPort := os.Getenv("REDIS_PORT")
	redisClient = redis.NewClient(&redis.Options{
		Addr:        fmt.Sprintf("%s:%s", redisHost, redisPort),
		DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		ContextTimeoutEnabled: true, MaxRetries: -1,
	})
	// Submission only needs PostgreSQL. The dispatcher retries Redis outages.
}
