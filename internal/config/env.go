package config

type Env struct {
	Environment           string
	MongoURI              string
	DBName                string
	JWTSecret             string
	RefreshTokenSecret    string
	AccessTokenTTLMinutes int
	RefreshTokenTTLDays   int
}

func LoadEnv() Env {
	Load()
	return Env{
		Environment:           AppEnv.Environment,
		MongoURI:              AppEnv.MongoURI,
		DBName:                AppEnv.DBName,
		JWTSecret:             AppEnv.JWTSecret,
		RefreshTokenSecret:    AppEnv.RefreshTokenSecret,
		AccessTokenTTLMinutes: int(AppEnv.AccessTokenTTL.Minutes()),
		RefreshTokenTTLDays:   int(AppEnv.RefreshTokenTTL.Hours() / 24),
	}
}
