package storeconfig

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Exercise the actual handshake, not only configuration flags.
func TestRedisTLSVerifiesCertificateAndHostname(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"DEPLOYMENT_ENV": "hosted", "REDIS_TLS": "true", "REDIS_HOST": host, "REDIS_PORT": port, "REDIS_CA_FILE": ca, "REDIS_POOL_SIZE": "8"} {
		t.Setenv(key, value)
	}
	config, err := Redis(8)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", config.Address, config.TLS)
	if err != nil {
		t.Fatal("trusted peer rejected:", err)
	}
	conn.Close()
	wrongHost := config.TLS.Clone()
	wrongHost.ServerName = "wrong.example.test"
	if conn, err := tls.Dial("tcp", config.Address, wrongHost); err == nil {
		conn.Close()
		t.Fatal("wrong hostname accepted")
	}
	untrusted := config.TLS.Clone()
	untrusted.RootCAs = x509.NewCertPool()
	if conn, err := tls.Dial("tcp", config.Address, untrusted); err == nil {
		conn.Close()
		t.Fatal("untrusted peer accepted")
	}
}
