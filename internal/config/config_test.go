package config

import (
	"testing"
)

func TestLoadFromMap_EnvironmentAllowlistAndDefaults(t *testing.T) {
	// Valid development config
	devCfg, err := LoadFromMap(map[string]string{
		"APP_ENV": "development",
	})
	if err != nil {
		t.Fatalf("expected valid development config, got error: %v", err)
	}
	if devCfg.DBName != "herevemarket_dev" {
		t.Fatalf("expected DBName herevemarket_dev, got %s", devCfg.DBName)
	}

	// Valid test config
	testCfg, err := LoadFromMap(map[string]string{
		"APP_ENV": "test",
	})
	if err != nil {
		t.Fatalf("expected valid test config, got error: %v", err)
	}
	if testCfg.DBName != "herevemarket_test" {
		t.Fatalf("expected DBName herevemarket_test, got %s", testCfg.DBName)
	}

	// Unknown environment rejected
	_, err = LoadFromMap(map[string]string{
		"APP_ENV": "unknown_env",
	})
	if err == nil {
		t.Fatal("expected error for unknown APP_ENV")
	}
}

func TestValidateConfig_EnvironmentIsolation(t *testing.T) {
	// Test environment cannot connect to production database name
	_, err := LoadFromMap(map[string]string{
		"APP_ENV": "test",
		"DB_NAME": "heremarket",
	})
	if err == nil {
		t.Fatal("expected error when test environment targets production database name heremarket")
	}

	// Development environment cannot connect to production Atlas SRV
	_, err = LoadFromMap(map[string]string{
		"APP_ENV":   "development",
		"MONGO_URI": "mongodb+srv://user:pass@herevemarket.wtveln1.mongodb.net/herevemarket_dev",
		"DB_NAME":   "herevemarket_dev",
	})
	if err == nil {
		t.Fatal("expected error when development environment connects to remote SRV cluster")
	}

	// Production cannot use weak or default dev secrets
	_, err = LoadFromMap(map[string]string{
		"APP_ENV":              "production",
		"MONGO_URI":            "mongodb+srv://app_user:strongpass@cluster.mongodb.net/heremarket",
		"DB_NAME":              "heremarket",
		"JWT_SECRET":           DefaultDevJWTSecret,
		"REFRESH_TOKEN_SECRET": "StrongProdRefreshSecret_9876543210_ABCDEF!",
	})
	if err == nil {
		t.Fatal("expected error when production uses default dev JWT_SECRET")
	}

	// Production cannot use identical JWT_SECRET and REFRESH_TOKEN_SECRET
	_, err = LoadFromMap(map[string]string{
		"APP_ENV":              "production",
		"MONGO_URI":            "mongodb+srv://app_user:strongpass@cluster.mongodb.net/heremarket",
		"DB_NAME":              "heremarket",
		"JWT_SECRET":           "StrongProdSecret_1234567890_ABCDEFGHIJKLMN!",
		"REFRESH_TOKEN_SECRET": "StrongProdSecret_1234567890_ABCDEFGHIJKLMN!",
	})
	if err == nil {
		t.Fatal("expected error when JWT_SECRET and REFRESH_TOKEN_SECRET are identical")
	}

	// Production cannot use root/admin DB user
	_, err = LoadFromMap(map[string]string{
		"APP_ENV":              "production",
		"MONGO_URI":            "mongodb+srv://root:strongpass@cluster.mongodb.net/heremarket",
		"DB_NAME":              "heremarket",
		"JWT_SECRET":           "StrongProdAccessSecret_1234567890_ABCDEFG!",
		"REFRESH_TOKEN_SECRET": "StrongProdRefreshSecret_9876543210_ABCDEF!",
	})
	if err == nil {
		t.Fatal("expected least-privilege error when production uses root DB user")
	}

	// Valid production config passes
	prodCfg, err := LoadFromMap(map[string]string{
		"APP_ENV":              "production",
		"MONGO_URI":            "mongodb+srv://herevemarket_app:strongpass@cluster.mongodb.net/heremarket",
		"DB_NAME":              "heremarket",
		"JWT_SECRET":           "StrongProdAccessSecret_1234567890_ABCDEFG!",
		"REFRESH_TOKEN_SECRET": "StrongProdRefreshSecret_9876543210_ABCDEF!",
	})
	if err != nil {
		t.Fatalf("expected valid production config to pass, got: %v", err)
	}

	// Seed guard blocks production and staging
	if err := CanRunSeed(prodCfg); err == nil {
		t.Fatal("expected CanRunSeed to block production environment")
	}
}
