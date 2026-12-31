package main

import (
	"context"
	"fmt"
	redis "github.com/redis/go-redis/v9"
	"log"
	"os"
	"time"
)

var redisClient *redis.Client

func initRedis(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	redisHost := os.Getenv("REDIS_HOST")
	redisPort := os.Getenv("REDIS_PORT")
	redisClient = redis.NewClient(&redis.Options{
		Addr:        fmt.Sprintf("%s:%s", redisHost, redisPort),
		DialTimeout: 2 * time.Second, ReadTimeout: 3 * time.Second, WriteTimeout: 2 * time.Second,
		ContextTimeoutEnabled: true, MaxRetries: -1,
	})
	_, err := redisClient.Ping(ctx).Result()
	if err != nil {
		log.Fatal("Error connecting to Redis")
	}
}
