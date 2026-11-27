package config

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

var AppEnv Config

type Config struct {
	Environment        string
	MongoURI           string
	DBName             string
	JWTSecret          string
	RefreshTokenSecret string
	AccessTokenTTL     time.Duration
	RefreshTokenTTL    time.Duration
	AllowedOrigins     []string
}

var ValidEnvironments = map[string]struct{}{
	"development": {},
	"staging":     {},
	"test":        {},
	"production":  {},
}

var DefaultDBNames = map[string]string{
	"development": "herevemarket_dev",
	"staging":     "herevemarket_staging",
	"test":        "herevemarket_test",
	"production":  "heremarket",
}

var AllowedDBNamesByEnv = map[string]map[string]struct{}{
	"development": {
		"herevemarket_dev": {},
	},
	"test": {
		"herevemarket_test": {},
	},
	"staging": {
		"herevemarket_staging": {},
	},
	"production": {
		"heremarket":        {},
		"herevemarket":      {},
		"herevemarket_prod": {},
	},
}

var AllowedLocalHosts = map[string]struct{}{
	"127.0.0.1":  {},
	"localhost":  {},
	"mongodb":    {},
	"mongo-test": {},
	"mongo-dev":  {},
}

var WeakSecrets = map[string]struct{}{
	"dev-access-secret-only-for-local-testing-32b":  {},
	"dev-refresh-secret-only-for-local-testing-32b": {},
	"dev-jwt-secret":                                {},
	"development_jwt_secret_change_me":              {},
	"supersecretkey":                                {},
	"secret":                                        {},
	"changeme":                                      {},
}

const (
	DefaultDevJWTSecret     = "dev-access-secret-only-for-local-testing-32b"
	DefaultDevRefreshSecret = "dev-refresh-secret-only-for-local-testing-32b"
)

func Load() {
	if err := godotenv.Load(); err != nil {
		log.Println(".env file not found, reading environment variables directly")
	}

	cfg, err := LoadFromMap(nil)
	if err != nil {
		log.Fatalf("FATAL CONFIG ERROR: %v", err)
	}
	AppEnv = cfg
}

func LoadFromMap(overrides map[string]string) (Config, error) {
	lookup := func(key string) string {
		if overrides != nil {
			if val, ok := overrides[key]; ok {
				return strings.TrimSpace(val)
			}
			return ""
		}
		return strings.TrimSpace(os.Getenv(key))
	}

	rawEnv := strings.ToLower(lookup("APP_ENV"))
	if rawEnv == "" {
		rawEnv = strings.ToLower(lookup("GO_ENV"))
	}
	if rawEnv == "" {
		rawEnv = "development"
	}

	if _, ok := ValidEnvironments[rawEnv]; !ok {
		return Config{}, fmt.Errorf("invalid APP_ENV %q: must be one of development, staging, test, production", rawEnv)
	}

	dbName := lookup("DB_NAME")
	if dbName == "" {
		dbName = DefaultDBNames[rawEnv]
	}

	mongoURI := lookup("MONGO_URI")
	if mongoURI == "" && (rawEnv == "development" || rawEnv == "test") {
		mongoURI = fmt.Sprintf("mongodb://127.0.0.1:27017/%s?replicaSet=rs0&directConnection=true", dbName)
	}

	jwtSecret := lookup("JWT_SECRET")
	if jwtSecret == "" {
		jwtSecret = lookup("ACCESS_TOKEN_SECRET")
	}
	if jwtSecret == "" && (rawEnv == "development" || rawEnv == "test") {
		jwtSecret = DefaultDevJWTSecret
	}

	refreshSecret := lookup("REFRESH_TOKEN_SECRET")
	if refreshSecret == "" && (rawEnv == "development" || rawEnv == "test") {
		refreshSecret = DefaultDevRefreshSecret
	}
	if refreshSecret == "" && jwtSecret != "" && lookup("REFRESH_TOKEN_SECRET") == "" && overrides == nil {
		// Backward compatibility when only JWT_SECRET is set in env, derive distinct HMAC key unless explicitly validated
		if rawEnv == "development" || rawEnv == "test" {
			refreshSecret = DefaultDevRefreshSecret
		}
	}

	accessTTL := parseDuration(lookup("ACCESS_TOKEN_TTL"), 20, time.Minute)
	refreshTTL := parseDuration(lookup("REFRESH_TOKEN_TTL"), 7, 24*time.Hour)

	var origins []string
	if rawOrigins := lookup("CORS_ALLOWED_ORIGINS"); rawOrigins != "" {
		for _, o := range strings.Split(rawOrigins, ",") {
			if trimmed := strings.TrimSpace(o); trimmed != "" {
				origins = append(origins, trimmed)
			}
		}
	} else if rawEnv == "production" || rawEnv == "staging" {
		origins = []string{"https://api.herevemarket.com", "https://siparisler.herevemarket.com", "https://herevemarket.com"}
	} else {
		origins = []string{"http://localhost:3000", "http://localhost:8080", "http://localhost:8081", "http://127.0.0.1:8080", "https://api.herevemarket.com", "https://siparisler.herevemarket.com"}
	}

	cfg := Config{
		Environment:        rawEnv,
		MongoURI:           mongoURI,
		DBName:             dbName,
		JWTSecret:          jwtSecret,
		RefreshTokenSecret: refreshSecret,
		AccessTokenTTL:     accessTTL,
		RefreshTokenTTL:    refreshTTL,
		AllowedOrigins:     origins,
	}

	if err := ValidateConfig(cfg); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func ValidateConfig(cfg Config) error {
	if _, ok := ValidEnvironments[cfg.Environment]; !ok {
		return fmt.Errorf("unknown environment %q", cfg.Environment)
	}

	// 1. Database name allowlist check per environment
	allowedDBs := AllowedDBNamesByEnv[cfg.Environment]
	if _, ok := allowedDBs[cfg.DBName]; !ok {
		return fmt.Errorf("database name %q is not permitted in %q environment", cfg.DBName, cfg.Environment)
	}

	if cfg.MongoURI == "" {
		return fmt.Errorf("MONGO_URI is required in %q environment", cfg.Environment)
	}

	host, uriDB, dbUser, isSRV, err := parseMongoURI(cfg.MongoURI)
	if err != nil {
		return fmt.Errorf("invalid MONGO_URI: %w", err)
	}

	if uriDB != "" {
		if _, ok := allowedDBs[uriDB]; !ok {
			return fmt.Errorf("MONGO_URI database path %q is not permitted in %q environment", uriDB, cfg.Environment)
		}
	}

	// 2. Block production cluster/user/DB in non-production environments
	if cfg.Environment != "production" {
		lowerHost := strings.ToLower(host)
		lowerUser := strings.ToLower(dbUser)
		if strings.Contains(lowerHost, "wtveln1.mongodb.net") ||
			strings.Contains(lowerHost, "prod") ||
			strings.Contains(lowerUser, "prod") ||
			uriDB == "heremarket" ||
			uriDB == "herevemarket" ||
			uriDB == "herevemarket_prod" {
			return errors.New("security violation: non-production environment is strictly blocked from connecting to production database")
		}
	}

	// 3. Test and Development environments must only connect to allowlisted local hosts
	if cfg.Environment == "test" || cfg.Environment == "development" {
		if isSRV {
			return fmt.Errorf("security violation: %s environment cannot connect to remote mongodb+srv clusters", cfg.Environment)
		}
		if host != "" {
			if _, ok := AllowedLocalHosts[strings.ToLower(host)]; !ok {
				return fmt.Errorf("security violation: host %q is not in %s local host allowlist", host, cfg.Environment)
			}
		}
	}

	// 4. Production and Staging least-privilege DB user and secret entropy validation
	if cfg.Environment == "production" || cfg.Environment == "staging" {
		lowerUser := strings.ToLower(dbUser)
		if lowerUser == "root" || lowerUser == "admin" || lowerUser == "superadmin" {
			return fmt.Errorf("least-privilege violation: database user %q is forbidden in %s", dbUser, cfg.Environment)
		}
		if cfg.Environment == "production" && (strings.Contains(lowerUser, "dev") || strings.Contains(lowerUser, "test") || strings.Contains(lowerUser, "staging")) {
			return errors.New("environment isolation violation: production cannot use non-production database user")
		}
		if cfg.Environment == "staging" && (strings.Contains(lowerUser, "dev") || strings.Contains(lowerUser, "test") || strings.Contains(lowerUser, "prod")) {
			return errors.New("environment isolation violation: staging must use dedicated staging database user")
		}

		if err := validateStrongSecret("JWT_SECRET", cfg.JWTSecret); err != nil {
			return err
		}
		if cfg.RefreshTokenSecret != "" {
			if err := validateStrongSecret("REFRESH_TOKEN_SECRET", cfg.RefreshTokenSecret); err != nil {
				return err
			}
			if cfg.JWTSecret == cfg.RefreshTokenSecret {
				return errors.New("JWT_SECRET and REFRESH_TOKEN_SECRET must be distinct values")
			}
		}
	}

	if cfg.JWTSecret == "" {
		return errors.New("JWT_SECRET cannot be empty")
	}

	if cfg.RefreshTokenSecret != "" && cfg.JWTSecret == cfg.RefreshTokenSecret {
		return errors.New("JWT_SECRET and REFRESH_TOKEN_SECRET must not be identical")
	}

	return nil
}

func CanRunSeed(cfg Config) error {
	if err := ValidateConfig(cfg); err != nil {
		return err
	}
	if cfg.Environment != "development" && cfg.Environment != "test" {
		return fmt.Errorf("seed operation is strictly forbidden in %q environment", cfg.Environment)
	}
	if cfg.DBName != "herevemarket_dev" && cfg.DBName != "herevemarket_test" {
		return fmt.Errorf("seed operation is forbidden on database %q", cfg.DBName)
	}
	return nil
}

func validateStrongSecret(name, secret string) error {
	trimmed := strings.TrimSpace(secret)
	if len(trimmed) < 32 {
		return fmt.Errorf("%s must be at least 32 characters in production/staging", name)
	}
	if _, isWeak := WeakSecrets[trimmed]; isWeak {
		return fmt.Errorf("%s cannot use a default or weak development value", name)
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "dev-") || strings.HasPrefix(lower, "test-") || strings.Contains(lower, "only-for-local-testing") {
		return fmt.Errorf("%s contains development/test placeholder pattern", name)
	}
	uniqueRunes := make(map[rune]struct{})
	for _, r := range trimmed {
		uniqueRunes[r] = struct{}{}
	}
	if len(uniqueRunes) < 10 {
		return fmt.Errorf("%s has insufficient character entropy", name)
	}
	return nil
}

func parseMongoURI(rawURI string) (host, dbName, username string, isSRV bool, err error) {
	trimmed := strings.TrimSpace(rawURI)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "mongodb+srv://") {
		isSRV = true
	} else if !strings.HasPrefix(lower, "mongodb://") {
		return "", "", "", false, errors.New("scheme must be mongodb:// or mongodb+srv://")
	}

	parsed, parseErr := url.Parse(trimmed)
	if parseErr != nil {
		return "", "", "", isSRV, parseErr
	}

	if parsed.User != nil {
		username = parsed.User.Username()
	}

	rawHost := parsed.Host
	if idx := strings.Index(rawHost, ","); idx != -1 {
		rawHost = rawHost[:idx]
	}
	if idx := strings.Index(rawHost, ":"); idx != -1 {
		rawHost = rawHost[:idx]
	}
	host = strings.TrimSpace(rawHost)
	dbName = strings.TrimPrefix(parsed.Path, "/")
	if idx := strings.Index(dbName, "/"); idx != -1 {
		dbName = dbName[:idx]
	}
	return host, strings.TrimSpace(dbName), strings.TrimSpace(username), isSRV, nil
}

func parseDuration(raw string, defaultVal int, unit time.Duration) time.Duration {
	if raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			return time.Duration(parsed) * unit
		}
	}
	return time.Duration(defaultVal) * unit
}
