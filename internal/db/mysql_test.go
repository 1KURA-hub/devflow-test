package db

import (
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

func TestNormalizeMySQLDSNAddsDefaultsAndPreservesExplicitTimeouts(t *testing.T) {
	raw := "devflow:devflow@tcp(127.0.0.1:3307)/devflow?charset=utf8mb4&parseTime=True&loc=Local"
	normalized, err := normalizeMySQLDSN(raw)
	if err != nil {
		t.Fatalf("normalizeMySQLDSN() unexpected error: %v", err)
	}

	parsed, err := mysqldriver.ParseDSN(normalized)
	if err != nil {
		t.Fatalf("ParseDSN(normalized) unexpected error: %v", err)
	}
	if parsed.Timeout != defaultMySQLIOTimeout {
		t.Fatalf("Timeout = %v, want %v", parsed.Timeout, defaultMySQLIOTimeout)
	}
	if parsed.ReadTimeout != defaultMySQLIOTimeout {
		t.Fatalf("ReadTimeout = %v, want %v", parsed.ReadTimeout, defaultMySQLIOTimeout)
	}
	if parsed.WriteTimeout != defaultMySQLIOTimeout {
		t.Fatalf("WriteTimeout = %v, want %v", parsed.WriteTimeout, defaultMySQLIOTimeout)
	}
	if !parsed.InterpolateParams {
		t.Fatalf("InterpolateParams = false, want true")
	}

	explicit := "devflow:devflow@tcp(127.0.0.1:3307)/devflow?timeout=3s&readTimeout=4s&writeTimeout=5s"
	normalizedExplicit, err := normalizeMySQLDSN(explicit)
	if err != nil {
		t.Fatalf("normalizeMySQLDSN(explicit) unexpected error: %v", err)
	}
	parsedExplicit, err := mysqldriver.ParseDSN(normalizedExplicit)
	if err != nil {
		t.Fatalf("ParseDSN(normalizedExplicit) unexpected error: %v", err)
	}
	if parsedExplicit.Timeout != 3*time.Second || parsedExplicit.ReadTimeout != 4*time.Second || parsedExplicit.WriteTimeout != 5*time.Second {
		t.Fatalf("explicit timeouts overwritten: timeout=%v read=%v write=%v",
			parsedExplicit.Timeout, parsedExplicit.ReadTimeout, parsedExplicit.WriteTimeout)
	}
	if !parsedExplicit.InterpolateParams {
		t.Fatalf("InterpolateParams = false, want true on explicit DSN")
	}
}
