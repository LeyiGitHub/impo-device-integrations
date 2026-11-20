package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	mysql "github.com/go-sql-driver/mysql"
)

func TestFixedMigrationMatchesReviewedSource(t *testing.T) {
	body, err := os.ReadFile("../../deploy/sql/ls26-network-control.sql")
	if err != nil {
		t.Fatal(err)
	}
	var statements []string
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			statements = append(statements, line)
		}
	}
	if strings.TrimSpace(strings.Join(statements, "\n")) != createSQL+";" {
		t.Fatal("operator SQL differs from reviewed migration")
	}
}

func TestDSNEnvironmentPrecedenceAndNoUnsafeDriverOptions(t *testing.T) {
	env := map[string]string{"DEVICE_GATEWAY_ENV": "test", "DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN": "fixture:secret@tcp(127.0.0.1:1)/dedicated?multiStatements=true&interpolateParams=true&allowAllFiles=true&sql_mode=unsafe", "DEVICE_GATEWAY_MYSQL_DSN": "other:secret@tcp(127.0.0.1:2)/registry"}
	lookup := func(name string) (string, bool) { value, present := env[name]; return value, present }
	cfg, source, err := configuredDSN(lookup)
	if err != nil || source != "DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN" || cfg.DBName != "dedicated" || cfg.MultiStatements || cfg.InterpolateParams || cfg.AllowAllFiles || len(cfg.Params) != 0 {
		t.Fatal("dedicated environment DSN or safe driver options were not preserved")
	}
	env["DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN"] = "invalid-dsn-secret"
	if _, _, err := configuredDSN(lookup); err == nil || err.Error() != "existing_dsn_invalid" {
		t.Fatal("invalid dedicated DSN fell back to a different database")
	}
	env["DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN"] = ""
	if _, _, err := configuredDSN(lookup); err == nil || err.Error() != "existing_dsn_empty" {
		t.Fatal("empty configured DSN silently fell back")
	}
	delete(env, "DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN")
	if cfg, source, err := configuredDSN(lookup); err != nil || source != "DEVICE_GATEWAY_MYSQL_DSN" || cfg.DBName != "registry" {
		t.Fatal("existing registry fallback unavailable")
	}
	env["DEVICE_GATEWAY_ENV"] = "prod"
	if _, _, err := configuredDSN(lookup); err == nil {
		t.Fatal("operator enabled outside the explicitly reviewed test environment")
	}
}

func TestArgumentsAndErrorsNeverPrintSecretsOrPermitSQL(t *testing.T) {
	for _, args := range [][]string{{"--dsn=secret-password"}, {"--sql=DROP TABLE anything"}, {"--apply=arbitrary"}, {"positional-secret"}, {"--expect-target-sha256=secret"}} {
		var output bytes.Buffer
		if run(args, func(string) (string, bool) { return "", false }, &output) == 0 || strings.Contains(output.String(), "secret") || strings.Contains(output.String(), "DROP") {
			t.Fatal("unexpected argument accepted or echoed")
		}
	}
	var output bytes.Buffer
	env := map[string]string{"DEVICE_GATEWAY_ENV": "test", "DEVICE_GATEWAY_MYSQL_DSN": "fixture:very-private-password@tcp(127.0.0.1:1)/dedicated"}
	if run([]string{"--apply=" + tableName}, func(name string) (string, bool) { value, present := env[name]; return value, present }, &output) == 0 || !strings.Contains(output.String(), "target_hash_confirmation_required") || strings.Contains(output.String(), "private-password") {
		t.Fatal("apply did not require database confirmation before connecting")
	}
	r, _ := failure(report{}, "fixed_class", &mysql.MySQLError{Number: 1142, Message: "raw-credential-or-user"})
	if r.ErrorCode != "fixed_class" || r.MySQLNumber != 1142 {
		t.Fatal("numeric-only SQL error classification lost")
	}
	r, _ = failure(report{}, "fixed_class", errors.New("raw-credential-or-user"))
	if r.ErrorCode != "fixed_class" || r.MySQLNumber != 0 {
		t.Fatal("driver error was exposed")
	}
}

func TestTargetDigestBindsServerDatabaseAndAuthenticatedPrincipal(t *testing.T) {
	baseline := targetDigest("server-one", "database", "principal@host")
	for _, actual := range []string{targetDigest("server-two", "database", "principal@host"), targetDigest("server-one", "other-database", "principal@host"), targetDigest("server-one", "database", "other-principal@host"), targetDigest("server-one", "database\nprincipal", "@host")} {
		if actual == baseline {
			t.Fatal("target digest did not bind the exact authenticated destination")
		}
	}
}
