package storeconfig

import (
	"net/url"
	"strings"
	"testing"
)

func databaseEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{"DATABASE_URL": "", "DEPLOYMENT_ENV": "", "DB_SSLMODE": "", "DB_SSLROOTCERT": "", "DB_MAX_CONNS": "", "DB_HOST": "::1", "DB_PORT": "5432", "DB_USER": "user@tenant", "DB_PASSWORD": "p@ss:/?# &", "DB_NAME": "jobs"} {
		t.Setenv(k, v)
	}
}

func TestDatabaseCredentialsEscapedAndHostedTLSRequired(t *testing.T) {
	databaseEnv(t)
	raw, n, err := Database(8)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	password, _ := u.User.Password()
	if password != "p@ss:/?# &" || u.User.Username() != "user@tenant" || u.Host != "[::1]:5432" || n != 8 {
		t.Fatal("lost database configuration")
	}
	t.Setenv("DEPLOYMENT_ENV", "hosted")
	raw, _, err = Database(8)
	if err != nil || !strings.Contains(raw, "sslmode=verify-full") {
		t.Fatal("hosted TLS missing", err)
	}
	t.Setenv("DATABASE_URL", "postgres://user:secret@host/db?sslmode=disable")
	if _, _, err = Database(8); err == nil {
		t.Fatal("insecure hosted URL accepted")
	}
	t.Setenv("DB_SSLMODE", "verify-full")
	t.Setenv("DB_SSLROOTCERT", "/etc/roots/db.pem")
	raw, _, err = Database(8)
	if err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(raw)
	if u.Query().Get("sslrootcert") != "/etc/roots/db.pem" {
		t.Fatal("CA missing")
	}
	t.Setenv("DB_MAX_CONNS", "101")
	if _, _, err = Database(8); err == nil {
		t.Fatal("unbounded pool")
	}
}

func TestRedisHostedTLSCannotBeDisabled(t *testing.T) {
	for k, v := range map[string]string{"DEPLOYMENT_ENV": "hosted", "REDIS_HOST": "redis.example.test", "REDIS_PORT": "6380", "REDIS_TLS": "", "REDIS_CA_FILE": "", "REDIS_POOL_SIZE": ""} {
		t.Setenv(k, v)
	}
	c, err := Redis(16)
	if err != nil {
		t.Fatal(err)
	}
	if c.TLS == nil || c.TLS.ServerName != "redis.example.test" || c.TLS.InsecureSkipVerify || c.PoolSize != 16 {
		t.Fatal("insecure Redis TLS")
	}
	t.Setenv("REDIS_TLS", "false")
	if _, err = Redis(16); err == nil {
		t.Fatal("hosted TLS bypass")
	}
	t.Setenv("REDIS_TLS", "true")
	t.Setenv("REDIS_CA_FILE", "/does/not/exist")
	if _, err = Redis(16); err == nil {
		t.Fatal("missing CA accepted")
	}
}
