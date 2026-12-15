package config

import "testing"

func TestStorageEnvVarAliases(t *testing.T) {
	t.Setenv("DYNAMODB_ENDPOINT", "")
	t.Setenv("AWS_ENDPOINT_URL_DYNAMODB", "http://ddb-alias:8000")
	t.Setenv("AWS_ENDPOINT_URL", "http://aws-fallback:8000")
	t.Setenv("FIRESTORE_DATABASE_ID", "custom-fs-db")
	t.Setenv("FIRESTORE_DATABASE", "legacy-fs-db")

	cfg := Load()
	if cfg.DynamoDBEndpoint != "http://ddb-alias:8000" {
		t.Fatalf("expected AWS_ENDPOINT_URL_DYNAMODB fallback, got %q", cfg.DynamoDBEndpoint)
	}
	if cfg.FirestoreDatabase != "custom-fs-db" {
		t.Fatalf("expected FIRESTORE_DATABASE_ID precedence, got %q", cfg.FirestoreDatabase)
	}

	t.Setenv("AWS_ENDPOINT_URL_DYNAMODB", "")
	t.Setenv("FIRESTORE_DATABASE_ID", "")
	cfg2 := Load()
	if cfg2.DynamoDBEndpoint != "http://aws-fallback:8000" {
		t.Fatalf("expected AWS_ENDPOINT_URL fallback, got %q", cfg2.DynamoDBEndpoint)
	}
	if cfg2.FirestoreDatabase != "legacy-fs-db" {
		t.Fatalf("expected FIRESTORE_DATABASE fallback, got %q", cfg2.FirestoreDatabase)
	}
}
