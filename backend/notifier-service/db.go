package main

import (
	"context"
	"errors"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/storeconfig"
	"github.com/jackc/pgx/v5/pgxpool"
)

func connectDB(parent context.Context, connections int) (*pgxpool.Pool, error) {
	address, limit, err := storeconfig.Database(connections)
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(address)
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	cfg.MaxConns = int32(limit)
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("database pool initialization failed")
	}
	if err = pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, errors.New("database connection failed")
	}
	return pool, nil
}
