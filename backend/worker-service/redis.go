package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/storeconfig"
	redis "github.com/redis/go-redis/v9"
	"log"
	"time"
)

var redisClient *redis.Client

func initRedis(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	slots, err := storeconfig.Limit("WORKER_CONCURRENCY", 8, 128)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := storeconfig.Redis(slots + 8)
	if err != nil {
		log.Fatal(err)
	}

	redisClient = redis.NewClient(&redis.Options{
		Addr: cfg.Address, Username: cfg.Username, Password: cfg.Password, TLSConfig: cfg.TLS, PoolSize: cfg.PoolSize, PoolTimeout: time.Second,
		DialTimeout: 2 * time.Second, ReadTimeout: 3 * time.Second, WriteTimeout: 2 * time.Second,
		ContextTimeoutEnabled: true, MaxRetries: -1,
	})
	_, err = redisClient.Ping(ctx).Result()
	if err != nil {
		log.Fatal("Error connecting to Redis")
	}
}
