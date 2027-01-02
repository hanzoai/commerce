package mpc

import (
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"zap-proto.io/go/transport"
)

const testToken = "service-account-token"

type testCerts struct {
	dir    string
	server tls.Certificate
	roots  *x509.CertPool
}

// certs is one CA, a server certificate and a client certificate on disk.
var certs = sync.OnceValues(func() (*testCerts, error) {
	dir, err := os.MkdirTemp("", "mpc-tls")
	if err != nil {
		return nil, err
	}
	caKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return nil, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caKey.Public(), caKey)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	leaf := func(name string, use x509.ExtKeyUsage) (tls.Certificate, error) {
		var none tls.Certificate
		key, err := mldsa.GenerateKey(mldsa.MLDSA65())
		if err != nil {
			return none, err
		}
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
			SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name},
			DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{use},
		}, ca, key.Public(), caKey)
		if err != nil {
			return none, err
		}
		pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return none, err
		}
		cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		priv := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
		if err := os.WriteFile(filepath.Join(dir, name+".crt"), cert, 0o600); err != nil {
			return none, err
		}
		if err := os.WriteFile(filepath.Join(dir, name+".key"), priv, 0o600); err != nil {
			return none, err
		}
		return tls.X509KeyPair(cert, priv)
	}
	server, err := leaf("server", x509.ExtKeyUsageServerAuth)
	if err != nil {
		return nil, err
	}
	if _, err := leaf("client", x509.ExtKeyUsageClientAuth); err != nil {
		return nil, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), caPEM, 0o600); err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return &testCerts{dir: dir, server: server, roots: roots}, nil
})

// secureZAP points the client at its certificate and at an IAM that issues
// testToken, and returns a server config that requires a client certificate.
func secureZAP(t *testing.T) *tls.Config {
	t.Helper()
	c, err := certs()
	if err != nil {
		t.Fatal(err)
	}
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		if id != "commerce" || secret != "s" || r.FormValue("resource") != mpcAudience {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"` + testToken + `","expires_in":3600}`))
	}))
	t.Cleanup(iam.Close)
	t.Setenv("HANZO_IAM_URL", iam.URL)
	t.Setenv("EGRESS_IAM_URL", "")
	t.Setenv("IAM_CLIENT_ID", "commerce")
	t.Setenv("IAM_CLIENT_SECRET", "s")
	t.Setenv("HANZO_ZAP_TLS_CERT", filepath.Join(c.dir, "client.crt"))
	t.Setenv("HANZO_ZAP_TLS_KEY", filepath.Join(c.dir, "client.key"))
	t.Setenv("HANZO_ZAP_TLS_CA", filepath.Join(c.dir, "ca.crt"))
	return transport.PurePQTLSConfig(&tls.Config{
		Certificates: []tls.Certificate{c.server},
		ClientCAs:    c.roots,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
}

// Without a client certificate the transport does not dial.
func TestZAPRequiresAClientCertificate(t *testing.T) {
	addr := freeTCPAddr(t)
	serveZAP(t, &signer{}, addr)
	t.Setenv("HANZO_ZAP_TLS_CERT", "")
	if err := newZAPTransport(addr).Health(context.Background()); err == nil {
		t.Fatal("reached the signer with no client certificate")
	}
}

func TestZAPServerName(t *testing.T) {
	secureZAP(t)
	for name, want := range map[string]string{"": "mpc.zt", "hanzo-pq-zap.internal": "hanzo-pq-zap.internal"} {
		t.Setenv("HANZO_ZAP_TLS_SERVER_NAME", name)
		cfg, err := clientTLS("mpc.zt:9801")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ServerName != want {
			t.Fatalf("server name = %q, want %q", cfg.ServerName, want)
		}
	}
}
