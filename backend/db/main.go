package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
	_ "github.com/lib/pq"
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

	target := os.Getenv("MIGRATION_TARGET")
	if target == "" {
		var exists bool
		if err = db.QueryRow("SELECT to_regclass('jobs') IS NOT NULL").Scan(&exists); err != nil {
			log.Fatal("cannot inspect migration state")
		}
		if exists {
			var owners bool
			if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='jobs' AND column_name='application_id')").Scan(&owners); err != nil {
				log.Fatal("cannot inspect ownership schema")
			}
			query := "SELECT EXISTS(SELECT 1 FROM jobs)"
			if owners {
				query = "SELECT EXISTS(SELECT 1 FROM jobs WHERE application_id IS NULL OR team_id IS NULL)"
			}
			var needsMapping bool
			if err = db.QueryRow(query).Scan(&needsMapping); err != nil {
				log.Fatal("cannot inspect legacy ownership")
			}
			if needsMapping {
				log.Fatal("legacy jobs need owners: run MIGRATION_TARGET=7, map jobs with access-admin, then rerun migrations")
			}
		}
		err = applyMigrations(migration)
	} else {
		version, parseErr := strconv.ParseUint(target, 10, 32)
		if parseErr != nil || version != 7 {
			log.Fatal("MIGRATION_TARGET only supports 7 for the ownership cutover")
		}
		current, dirty, inspectErr := migration.Version()
		if inspectErr != nil && inspectErr != migrate.ErrNilVersion {
			log.Fatal("cannot inspect migration version")
		}
		if dirty || current > uint(version) {
			log.Fatal("staged migration refuses dirty state or downgrade")
		}
		err = migration.Migrate(uint(version))
		if err == migrate.ErrNoChange {
			err = nil
		}
	}
	if err != nil {
		log.Fatalf("Error applying migrations: %v", err)
	}

	fmt.Println("Migration applied successfully")
}

func applyMigrations(migration *migrate.Migrate) error {
	err := migration.Up()
	if err == migrate.ErrNoChange {
		return nil
	}
	return err
}
