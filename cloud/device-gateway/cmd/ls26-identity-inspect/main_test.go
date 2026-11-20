package main

import (
	"encoding/json"
	"fmt"
	mysql "github.com/go-sql-driver/mysql"
	"strings"
	"testing"
)

func TestOnlyTypedDatabaseErrorIsSerialized(t *testing.T) {
	sensitive := "DO_NOT_EXPOSE_PASSWORD_ADDRESS_OR_QUERY"
	r := classify(fmt.Errorf("%s: %w", sensitive, &mysql.MySQLError{Number: 1054, Message: sensitive}))
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), sensitive) || r.MySQLError == nil || *r.MySQLError != 1054 || r.Success {
		t.Fatal("typed-only diagnostic contract violated")
	}
}
func TestCredentialColumnNeverSelectedAsValue(t *testing.T) {
	if !strings.HasPrefix(legacyExplain, "EXPLAIN SELECT") || strings.Contains(identityQuery, "secret") || strings.Contains(identityQuery, "credential") || strings.Contains(metadataQuery, "SELECT secret") {
		t.Fatal("secret values could be selected")
	}
	projection := strings.Split(secretShapeQuery, "FROM device d")[0]
	if strings.Contains(projection, "SELECT d.secret") || !strings.Contains(projection, "JSON_VALID(d.secret)") || !strings.Contains(projection, "JSON_TYPE(d.secret)") {
		t.Fatal("derived-only boolean projection violated")
	}
}
