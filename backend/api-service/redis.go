package main

import (
	"github.com/aditya-130103/distributed-job-scheduler/backend/storeconfig"
	"log"
	"time"

	redis "github.com/redis/go-redis/v9"
)

var redisClient *redis.Client

func initRedis() {
	cfg, err := storeconfig.Redis(16)
	if err != nil {
		log.Fatal(err)
	}

	redisClient = redis.NewClient(&redis.Options{
		Addr: cfg.Address, Username: cfg.Username, Password: cfg.Password, TLSConfig: cfg.TLS, PoolSize: cfg.PoolSize, PoolTimeout: time.Second,
		DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		ContextTimeoutEnabled: true, MaxRetries: -1,
	})
	// Submission only needs PostgreSQL. The dispatcher retries Redis outages.
}
