package main

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
)

func TestDiagnosticClassesNeverExposePrivateErrorValues(t *testing.T) {
	const private = "PRIVATE_DSN_CREDENTIAL_MUST_NOT_APPEAR"
	cases := []struct {
		err   error
		class string
	}{
		{&net.DNSError{Err: private, Name: private}, "dns"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, "connection_refused"},
		{x509.UnknownAuthorityError{}, "tls_certificate"},
		{errors.New(private), "unclassified"},
	}
	for _, c := range cases {
		result, _ := failure(report{}, "existing_mysql_connect_failed", c.err)
		if result.DBErrorClass != c.class {
			t.Fatalf("class=%s want=%s", result.DBErrorClass, c.class)
		}
		raw, err := json.Marshal(result)
		if err != nil || strings.Contains(string(raw), private) {
			t.Fatal("private diagnostic content escaped")
		}
	}
}
