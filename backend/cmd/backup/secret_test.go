package main

import (
	"slices"
	"testing"
)

func TestSecretRecordsEveryURLPassword(t *testing.T) {
	c := &command{}
	c.secret("postgres://user:inuserinfo@db:5432/app?sslmode=disable&password=inquery")
	for _, want := range []string{"inuserinfo", "inquery"} {
		if !slices.Contains(c.secrets, want) {
			t.Fatalf("secrets = %d values, missing the %q password", len(c.secrets), want)
		}
	}
}
