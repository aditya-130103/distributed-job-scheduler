// Package storeconfig centralizes bounded, secret-safe store configuration.
package storeconfig

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
)

func Limit(name string, fallback, max int) (int, error) {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > max {
		return 0, fmt.Errorf("%s must be between 1 and %d", name, max)
	}
	return value, nil
}

// Database returns a libpq-compatible URL; pool settings stay out of the URL
// so the same TLS contract works for pgx services and the SQL migration driver.
func Database(defaultConnections int) (string, int, error) {
	limit, err := Limit("DB_MAX_CONNS", defaultConnections, 100)
	if err != nil {
		return "", 0, err
	}
	var u *url.URL
	if raw := os.Getenv("DATABASE_URL"); raw != "" {
		u, err = url.Parse(raw)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || u.Fragment != "" {
			return "", 0, errors.New("invalid DATABASE_URL")
		}
	} else {
		for _, key := range []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "DB_NAME"} {
			if os.Getenv(key) == "" {
				return "", 0, fmt.Errorf("%s is required", key)
			}
		}
		u = &url.URL{Scheme: "postgres", Host: net.JoinHostPort(os.Getenv("DB_HOST"), os.Getenv("DB_PORT")), User: url.UserPassword(os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD")), Path: "/" + os.Getenv("DB_NAME")}
	}
	q := u.Query()
	mode := os.Getenv("DB_SSLMODE")
	if mode == "" {
		mode = q.Get("sslmode")
	}
	if mode == "" {
		mode = "disable"
		if os.Getenv("DEPLOYMENT_ENV") == "hosted" {
			mode = "verify-full"
		}
	}
	if mode != "disable" && mode != "verify-full" {
		return "", 0, errors.New("DB_SSLMODE must be disable or verify-full")
	}
	if os.Getenv("DEPLOYMENT_ENV") == "hosted" && mode != "verify-full" {
		return "", 0, errors.New("hosted PostgreSQL requires verify-full TLS")
	}
	q.Set("sslmode", mode)
	if ca := os.Getenv("DB_SSLROOTCERT"); ca != "" {
		q.Set("sslrootcert", ca)
	}
	q.Set("connect_timeout", "5")
	u.RawQuery = q.Encode()
	return u.String(), limit, nil
}

type RedisConfig struct {
	Address, Username, Password string
	PoolSize                    int
	TLS                         *tls.Config
}

func Redis(defaultPool int) (RedisConfig, error) {
	var c RedisConfig
	var err error
	c.PoolSize, err = Limit("REDIS_POOL_SIZE", defaultPool, 256)
	if err != nil {
		return c, err
	}
	host, port := os.Getenv("REDIS_HOST"), os.Getenv("REDIS_PORT")
	if host == "" || port == "" {
		return c, errors.New("REDIS_HOST and REDIS_PORT are required")
	}
	c.Address = net.JoinHostPort(host, port)
	c.Username, c.Password = os.Getenv("REDIS_USERNAME"), os.Getenv("REDIS_PASSWORD")
	encrypted := os.Getenv("REDIS_TLS")
	if encrypted == "" {
		encrypted = "false"
		if os.Getenv("DEPLOYMENT_ENV") == "hosted" {
			encrypted = "true"
		}
	}
	if encrypted != "true" && encrypted != "false" {
		return c, errors.New("REDIS_TLS must be true or false")
	}
	if encrypted != "true" && os.Getenv("DEPLOYMENT_ENV") == "hosted" {
		return c, errors.New("hosted Redis requires verified TLS")
	}
	if encrypted == "true" {
		c.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
		if path := os.Getenv("REDIS_CA_FILE"); path != "" {
			pem, readErr := os.ReadFile(path)
			if readErr != nil {
				return c, errors.New("cannot read REDIS_CA_FILE")
			}
			roots, rootErr := x509.SystemCertPool()
			if rootErr != nil {
				roots = x509.NewCertPool()
			}
			if !roots.AppendCertsFromPEM(pem) {
				return c, errors.New("REDIS_CA_FILE contains no certificates")
			}
			c.TLS.RootCAs = roots
		}
	}
	return c, nil
}
