package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/storeconfig"
	"github.com/jackc/pgx/v5/pgxpool"
	"log"
	"log/slog"
	"time"
)

var db *pgxpool.Pool

func initDB(parent context.Context) {
	address, limit, err := storeconfig.Database(8)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(address)
	if err != nil {
		log.Fatal("invalid database configuration")
	}
	cfg.MaxConns = int32(limit)
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	db, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatal("database pool initialization failed")
	}
	if err = db.Ping(ctx); err != nil {
		log.Fatal("database connection failed")
	}
	slog.Info("database.connected", "max_connections", limit)
}
