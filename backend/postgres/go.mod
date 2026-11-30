module github.com/zt4ff/gokue/backend/postgres/v2

go 1.22.2

require (
	github.com/jackc/pgx/v5 v5.7.2
	github.com/zt4ff/gokue/v2 v2.3.0
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.uber.org/zap v1.28.0 // indirect
	golang.org/x/crypto v0.31.0 // indirect
	golang.org/x/sync v0.10.0 // indirect
	golang.org/x/text v0.21.0 // indirect
)

replace github.com/zt4ff/gokue/v2 => ../..
