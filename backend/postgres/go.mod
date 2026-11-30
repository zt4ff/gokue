module github.com/zt4ff/gokue/backend/postgres/v2

go 1.25.0

require (
	github.com/jackc/pgx/v5 v5.13.0
	github.com/zt4ff/gokue/v2 v2.3.0
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.uber.org/zap v1.28.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

replace github.com/zt4ff/gokue/v2 => ../..
