// access-admin is a trusted operator command. It is never exposed over HTTP.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) < 2 {
		return fmt.Errorf("usage: access-admin team|application|member|bootstrap-admin|remove-member|key|revoke-key|map-legacy [flags]")
	}
	command := os.Args[1]
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	name := f.String("name", "", "display name")
	slug := f.String("slug", "", "unique slug")
	team := f.String("team", "", "team UUID")
	app := f.String("application", "", "application UUID")
	issuer := f.String("issuer", "", "verified OIDC issuer")
	subject := f.String("subject", "", "verified OIDC subject")
	role := f.String("role", "viewer", "viewer, operator or owner")
	key := f.String("key", "", "key UUID")
	days := f.Int("days", 90, "key lifetime, 1-365 days")
	all := f.Bool("all-legacy", false, "explicitly map every currently unowned job")
	job := f.String("job", "", "map one unowned job UUID")
	if err := f.Parse(os.Args[2:]); err != nil {
		return err
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		for _, v := range []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "DB_NAME"} {
			if os.Getenv(v) == "" {
				return fmt.Errorf("%s or DATABASE_URL is required", v)
			}
		}
		u := url.URL{Scheme: "postgres", Host: net.JoinHostPort(os.Getenv("DB_HOST"), os.Getenv("DB_PORT")), User: url.UserPassword(os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD")), Path: "/" + os.Getenv("DB_NAME"), RawQuery: "sslmode=disable"}
		dbURL = u.String()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("invalid database configuration")
	}
	defer pool.Close()
	var id string
	switch command {
	case "team":
		if *name == "" || *slug == "" {
			return fmt.Errorf("name and slug required")
		}
		err = pool.QueryRow(ctx, "INSERT INTO teams(name,slug) VALUES($1,$2) RETURNING id::text", *name, *slug).Scan(&id)
	case "application":
		if *name == "" || *slug == "" || *team == "" {
			return fmt.Errorf("name, slug and team required")
		}
		err = pool.QueryRow(ctx, "INSERT INTO applications(team_id,name,slug) VALUES($1,$2,$3) RETURNING id::text", *team, *name, *slug).Scan(&id)
	case "bootstrap-admin":
		if *issuer == "" || *subject == "" {
			return fmt.Errorf("issuer and subject of an existing signed-in user required")
		}
		tx, e := pool.Begin(ctx)
		if e != nil {
			return fmt.Errorf("database transaction failed")
		}
		defer tx.Rollback(ctx)
		if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(735219004)"); e != nil {
			return fmt.Errorf("bootstrap lock failed")
		}
		var exists bool
		if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE platform_admin)").Scan(&exists); e != nil {
			return fmt.Errorf("bootstrap lookup failed")
		}
		if exists {
			return fmt.Errorf("a platform administrator already exists; bootstrap is closed")
		}
		if e = tx.QueryRow(ctx, "UPDATE users SET platform_admin=true WHERE oidc_issuer=$1 AND oidc_subject=$2 AND enabled RETURNING id::text", *issuer, *subject).Scan(&id); e != nil {
			return fmt.Errorf("enabled identity not found; sign in once first")
		}
		err = tx.Commit(ctx)
	case "member":
		if *team == "" || *issuer == "" || *subject == "" || (*role != "viewer" && *role != "operator" && *role != "owner") {
			return fmt.Errorf("team, issuer, subject and valid role required")
		}
		err = pool.QueryRow(ctx, `WITH u AS (INSERT INTO users(oidc_issuer,oidc_subject,name) VALUES($1,$2,$3)
   ON CONFLICT(oidc_issuer,oidc_subject) DO UPDATE SET oidc_subject=excluded.oidc_subject RETURNING id)
   INSERT INTO team_memberships(team_id,user_id,role) SELECT $4,id,$5 FROM u
   ON CONFLICT(team_id,user_id) DO UPDATE SET role=excluded.role RETURNING user_id::text`, *issuer, *subject, *name, *team, *role).Scan(&id)
	case "remove-member":
		tag, e := pool.Exec(ctx, `DELETE FROM team_memberships m USING users u WHERE m.user_id=u.id AND m.team_id=$1 AND u.oidc_issuer=$2 AND u.oidc_subject=$3`, *team, *issuer, *subject)
		err = e
		id = fmt.Sprintf("removed %d memberships", tag.RowsAffected())
	case "key":
		if *app == "" || *days < 1 || *days > 365 {
			return fmt.Errorf("application and days between 1 and 365 required")
		}
		secret := rand.Text() + rand.Text()
		hash := sha256.Sum256([]byte(secret))
		err = pool.QueryRow(ctx, "INSERT INTO api_keys(application_id,secret_hash,expires_at) VALUES($1,$2,now()+($3 * interval '1 day')) RETURNING id::text", *app, hash[:], *days).Scan(&id)
		if err == nil {
			return json.NewEncoder(os.Stdout).Encode(map[string]string{"key_id": id, "api_key": "sj_" + id + "." + secret})
		}
	case "revoke-key":
		tag, e := pool.Exec(ctx, "UPDATE api_keys SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL", *key)
		err = e
		id = fmt.Sprintf("revoked %d keys", tag.RowsAffected())
	case "map-legacy":
		if *app == "" || (*all == (*job != "")) {
			return fmt.Errorf("application and exactly one of --all-legacy or --job required")
		}
		tx, e := pool.Begin(ctx)
		if e != nil {
			return fmt.Errorf("database transaction failed")
		}
		defer tx.Rollback(ctx)
		var teamID string
		if e = tx.QueryRow(ctx, "SELECT team_id::text FROM applications WHERE id=$1 FOR SHARE", *app).Scan(&teamID); e != nil {
			return fmt.Errorf("application not found")
		}
		tag, e := tx.Exec(ctx, `UPDATE jobs SET team_id=$1,application_id=$2 WHERE application_id IS NULL AND ($3='' OR id::text=$3)`, teamID, *app, *job)
		if e != nil {
			return fmt.Errorf("legacy mapping failed")
		}
		err = tx.Commit(ctx)
		id = fmt.Sprintf("mapped %d jobs", tag.RowsAffected())
	default:
		return fmt.Errorf("unknown command")
	}
	if err != nil {
		return fmt.Errorf("operation failed; check identifiers, uniqueness and database access")
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{"result": id})
}
