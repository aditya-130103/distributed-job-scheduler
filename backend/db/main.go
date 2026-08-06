package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	_ "github.com/lib/pq"
	"log"
	"os"
	"fmt"
	"context"
	"database/sql"
)

func main() {
	err := godotenv.Load()
	if err != nil {
		log.Println("no .env file, reading from environment")
	}

	dbHost := os.Getenv("DB_HOST")
	dbPort := os.Getenv("DB_PORT")
	dbUser := os.Getenv("DB_USER")
	dbPassword := os.Getenv("DB_PASSWORD")
	dbName := os.Getenv("DB_NAME")
	if dbHost == "" || dbPort == "" || dbUser == "" || dbPassword == "" || dbName == "" {
		log.Fatal("DB_HOST, DB_PORT, DB_USER, DB_PASSWORD, DB_NAME are not set")
	}
	
	dbURL := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", dbUser, dbPassword, dbHost, dbPort, dbName)

	postgressPool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		log.Fatal("Error creating postgress pool")
	}
	defer postgressPool.Close()

	err = postgressPool.Ping(context.Background())
	if err != nil {
		log.Fatal("Error pinging postgress pool")
	}

	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		log.Fatal("Error opening database")
	}
	defer db.Close()

	driver, err := postgres.WithInstance(db, &postgres.Config{})
	if err != nil {
		log.Fatal("Error creating postgres driver")
	}
	
	migration, err := migrate.NewWithDatabaseInstance(
		"file://migrations",
		"postgres",
		driver,
	)
	if err != nil {
		log.Fatal("Error creating migrate instance")
	}

	err = migration.Up()
	if err != nil {
		log.Fatal("Error applying migrations")
	}

	fmt.Println("Migration applied successfully")
}