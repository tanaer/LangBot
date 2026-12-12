package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

func (b *Bridge) startManagementTLS() error {
	dir := os.Getenv("MANAGEMENT_TLS_DIR")
	if dir == "" {
		return nil
	}
	addr := os.Getenv("MANAGEMENT_TLS_ADDR")
	if addr == "" {
		addr = ":1240"
	}
	cert, e := tls.LoadX509KeyPair(filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"))
	if e != nil {
		return e
	}
	ca, e := os.ReadFile(filepath.Join(dir, "client-ca.crt"))
	if e != nil {
		return e
	}
	trust := x509.NewCertPool()
	if !trust.AppendCertsFromPEM(ca) {
		return errors.New("invalid management client CA")
	}
	l, e := net.Listen("tcp", addr)
	if e != nil {
		return e
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/events/{$}", b.handleEventsPage)
	mux.HandleFunc("/admin/events/api", b.handleEventsAPI)
	mux.HandleFunc("/admin/events/memory", b.memoryAPI)
	s := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}, ClientCAs: trust, ClientAuth: tls.RequireAndVerifyClientCert}}
	go func() {
		if e := s.ServeTLS(l, "", ""); e != nil && !errors.Is(e, http.ErrServerClosed) {
			log.Printf("[admin] TLS stopped: %v", e)
		}
	}()
	return nil
}
