module github.com/cleat-team/cleat/examples

go 1.27.0

toolchain go1.27.5

require (
	github.com/cleat-team/cleat/cleat v0.0.0
	github.com/cleat-team/cleat/cleat/backendkit v0.7.2-0.20261216221952-9c93126bb434
	github.com/cleat-team/cleat/examples/fooddash/clients v0.0.0
	github.com/google/uuid v1.6.0
)

require (
	filippo.io/edwards25519 v1.2.0 // indirect
	github.com/bytecodealliance/wasmtime-go/v51 v51.0.0 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	// cleat/'s own packages (cleat/dagrun, cleat/cleattest, ...) transitively
	// import the root module (plugins/dag for dagrun, engine for cleattest),
	// so examples needs both replaces, not just cleat/'s -- a replace directive
	// is not transitive across module boundaries.
	github.com/cleat-team/cleat v0.6.1 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-sql-driver/mysql v1.10.2 // indirect
	github.com/golang-sql/civil v0.0.0-20220223132316-b832511892a9 // indirect
	github.com/golang-sql/sqlexp v0.1.0 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.30.0 // indirect
	github.com/lib/pq v1.12.3 // indirect
	github.com/microsoft/go-mssqldb v1.12.0 // indirect
	github.com/shopspring/decimal v1.4.0 // indirect
	github.com/tetratelabs/wazero v1.12.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	go.opentelemetry.io/proto/otlp v1.11.0 // indirect
	golang.org/x/crypto v0.60.0 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20260928230214-8a89bd6388cc // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260928230214-8a89bd6388cc // indirect
	google.golang.org/grpc v1.83.2 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace (
	github.com/cleat-team/cleat => ../
	github.com/cleat-team/cleat/cleat => ../cleat
	// backendkit is its OWN module, not a package of cleat/ -- so requiring
	// cleat/ does not make it reachable and it needs its own pair. The
	// distinction is invisible while a go.work is in effect, which resolves
	// every module in the workspace: `go build` passes and `GOWORK=off go
	// build` does not. scripts/check-test-only-code.sh runs with GOWORK=off
	// and is what catches it.
	github.com/cleat-team/cleat/cleat/backendkit => ../cleat/backendkit
)

replace github.com/cleat-team/cleat/examples/fooddash/clients => ./fooddash/clients
