// Command server is the central server: it ingests batches from drone agents,
// keeps fleet state, raises alerts, delivers commands and streams live data to
// the dashboard.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"drone-telemetry/internal/alerts"
	"drone-telemetry/internal/api"
	"drone-telemetry/internal/clock"
	"drone-telemetry/internal/commands"
	"drone-telemetry/internal/config"
	"drone-telemetry/internal/ingest"
	"drone-telemetry/internal/obs"
	obsmetrics "drone-telemetry/internal/obs/metrics"
	"drone-telemetry/internal/seed"
	"drone-telemetry/internal/seed/gen"
	"drone-telemetry/internal/shard"
	"drone-telemetry/internal/store"
	"drone-telemetry/internal/stream"
	"drone-telemetry/simulator"
)

// apiDB is what the dashboard API asks the database.
type apiDB struct {
	area     api.AreaSearch
	logs     api.LogSearch
	resolved api.ResolvedAlerts
	status   api.AlertStatus
	commands *commands.Service // also serves the agents' long-polls
	history  api.HistorySearch
	// seedInfo answers the simulator's GET /v1/seed.
	seedInfo func(context.Context) (store.SeedInfo, bool, error)
}

// Config holds the server's settings (central server design, "Configuration").
type Config struct {
	DatabaseURL       string // DATABASE_URL: PostgreSQL connection string
	DBMaxConns        int    // DB_MAX_CONNS: connection pool size
	Writer            store.WriterConfig
	Retention         store.Retention // TELEMETRY_RETENTION, LOG_RETENTION, PARTITIONS_AHEAD
	PartitionUpkeep   time.Duration   // PARTITION_UPKEEP_INTERVAL: how often partitions are made and dropped; under 1h
	PartitionLock     time.Duration   // PARTITION_LOCK_TIMEOUT: how long upkeep waits for a table lock
	RollupInterval    time.Duration   // ROLLUP_INTERVAL: how often telemetry_1m is recomputed
	RollupWindow      time.Duration   // ROLLUP_WINDOW: how far back each rollup pass recomputes; at least ROLLUP_INTERVAL + 1m
	RollupRetention   time.Duration   // ROLLUP_RETENTION: how long telemetry_1m rows are kept
	EventRetention    time.Duration   // EVENT_RETENTION: how long Resolved alerts and finished commands are kept
	EventInterval     time.Duration   // EVENT_RETENTION_INTERVAL: how often old events are deleted
	ShardCount        int             // SHARD_COUNT: workers that own drone state
	ShardInbox        int             // SHARD_INBOX: batches each worker queues
	StaleAfter        time.Duration   // STALE_AFTER: frames older than this skip alerts; logs are marked late
	DedupKeys         int             // DEDUP_KEYS: (boot_id, seq) keys each drone remembers per stream
	DroneRowInterval  time.Duration   // DRONE_ROW_INTERVAL: least time between writes of a drone's latest state
	OfflineAfter      time.Duration   // OFFLINE_AFTER: silence, by server receive time, before a drone is Offline
	PresenceSweep     time.Duration   // PRESENCE_SWEEP_INTERVAL: how often each shard looks for silent drones
	HTTPAddr          string          // HTTP_ADDR: agent, REST and WebSocket traffic
	IngestMaxBody     int64           // INGEST_MAX_BODY_BYTES: largest ingest body as sent (compressed)
	IngestMaxInflated int64           // INGEST_MAX_DECOMPRESSED_BYTES: largest a gzipped body may decompress to
	IngestReadTimeout time.Duration   // INGEST_READ_TIMEOUT: time allowed to read one ingest body
	ClockSkewMax      time.Duration   // CLOCK_SKEW_MAX: how far ahead of the server's clock a log or frame may be
	ClockSkewLog      time.Duration   // CLOCK_SKEW_LOG_INTERVAL: least time between two clock skew logs of one drone
	IdleTimeout       time.Duration   // HTTP_IDLE_TIMEOUT: how long an idle keep-alive connection stays open
	WSClientBuffer    int             // WS_CLIENT_BUFFER: messages queued per dashboard client
	WSPingInterval    time.Duration   // WS_PING_INTERVAL: how often dashboard clients are pinged; two missed pongs close one
	WSWriteTimeout    time.Duration   // WS_WRITE_TIMEOUT: time allowed for one write to a dashboard client
	WSMaxSubs         int             // WS_MAX_SUBSCRIPTIONS: subscriptions one dashboard connection may hold
	WSLogRate         int             // WS_LOG_RATE: log lines per second one logs subscription is sent
	FleetDeltas       time.Duration   // FLEET_DELTA_INTERVAL: how often each changed drone's newest state goes to the fleet stream
	FleetSummary      time.Duration   // FLEET_SUMMARY_INTERVAL: how often the fleet's counts go to the fleet stream
	APIPageSize       int             // API_PAGE_SIZE: drones per page of GET /api/drones
	APIDBTimeout      time.Duration   // API_DB_TIMEOUT: time allowed for a dashboard request's database query
	APILogLimitMax    int             // API_LOG_LIMIT_MAX: the largest page GET /api/logs returns
	HealthInterval    time.Duration   // HEALTH_CHECK_INTERVAL: how often /readyz's database check pings, and how long a ping may take; also how long a shard worker may be on one message
	WriteLagMax       time.Duration   // DB_WRITE_LAG_MAX: the oldest row the database writer holds may wait this long before /readyz reports degraded
	PprofAddr         string          // PPROF_ADDR: the debug port serving pprof; empty for none
	WSAllowedOrigins  []string        // WS_ALLOWED_ORIGINS: browser origins allowed on /ws
	AlertRulesFile    string          // ALERT_RULES_FILE: the alert rules (alerts.yaml)
	AlertPublish      time.Duration   // ALERT_PUBLISH_INTERVAL: least time between two published updates of one open alert
	CommandTimeout    time.Duration   // COMMAND_TIMEOUT: deadline for a command to reach a final state
	CommandPollWait   time.Duration   // COMMAND_POLL_WAIT: how long an agent's long-poll waits when it names no wait
	CommandPollMax    time.Duration   // COMMAND_POLL_MAX_WAIT: the longest wait an agent's long-poll may name
	CommandSweep      time.Duration   // COMMAND_SWEEP_INTERVAL: how often open commands past their deadline time out
	ShutdownTimeout   time.Duration   // SHUTDOWN_TIMEOUT: time allowed for a graceful stop
	StartupTimeout    time.Duration   // STARTUP_TIMEOUT: time allowed for start-up (schema, partitions, seed, stored drones) before the server exits
	LogLevel          string          // LOG_LEVEL: debug, info, warn or error; debug logs every batch

	// The seed (data layer design, "Seed data"), loaded when the database
	// holds no drones. Its settings are shared with the simulator, so the
	// seeded history and the live drones agree.
	Seed           bool     // SEED: load the demo data into an empty database
	SimSeed        uint64   // SIM_SEED: the drone models' seed
	DroneCount     int      // DRONE_COUNT: the Nominal fleet
	DroneIDOffset  int      // DRONE_ID_OFFSET: the Nominal fleet is numbered from DRONE_ID_OFFSET+1
	KernelLogRate  float64  // KERNEL_LOG_RATE: kernel events per drone per second, in the seeded logs
	WarningAtStart []string // WARNING_AT_START: drones whose history ends mid-breach

	// seedShape, set only by tests, shrinks the seed: its History, Recent,
	// OfflineFor and Episodes replace the demo's defaults (zero keeps one).
	// Not a setting: the seed's shape describes the demo.
	seedShape gen.Config
}

func loadConfig(env *config.Env) (Config, error) {
	cfg := Config{
		DatabaseURL: env.String("DATABASE_URL", "postgres://fleet:fleet@postgres:5432/fleet?sslmode=disable"),
		DBMaxConns:  env.Int("DB_MAX_CONNS", 20, 1),
		Writer: store.WriterConfig{
			FlushInterval: env.Duration("DB_FLUSH_INTERVAL", 200*time.Millisecond),
			FlushRows:     env.Int("DB_FLUSH_ROWS", 5000, 1),
			QueueRows:     env.Int("DB_QUEUE_ROWS", 50000, 1),
		},
		Retention: store.Retention{
			Telemetry: env.Duration("TELEMETRY_RETENTION", 6*time.Hour),
			Logs:      env.Duration("LOG_RETENTION", 2*time.Hour),
			Ahead:     env.Int("PARTITIONS_AHEAD", 3, 1),
		},
		PartitionUpkeep:   env.Duration("PARTITION_UPKEEP_INTERVAL", 5*time.Minute),
		PartitionLock:     env.Duration("PARTITION_LOCK_TIMEOUT", 2*time.Second),
		RollupInterval:    env.Duration("ROLLUP_INTERVAL", store.DefaultRollupInterval),
		RollupWindow:      env.Duration("ROLLUP_WINDOW", store.DefaultRollupWindow),
		RollupRetention:   env.Duration("ROLLUP_RETENTION", store.DefaultRollupRetention),
		EventRetention:    env.Duration("EVENT_RETENTION", store.DefaultEventRetention),
		EventInterval:     env.Duration("EVENT_RETENTION_INTERVAL", store.DefaultEventInterval),
		ShardCount:        env.Int("SHARD_COUNT", 32, 1),
		ShardInbox:        env.Int("SHARD_INBOX", 256, 1),
		StaleAfter:        env.Duration("STALE_AFTER", 30*time.Second),
		DedupKeys:         env.Int("DEDUP_KEYS", shard.DefaultDedupKeys, 1),
		DroneRowInterval:  env.Duration("DRONE_ROW_INTERVAL", shard.DefaultRowInterval),
		OfflineAfter:      env.Duration("OFFLINE_AFTER", shard.DefaultOfflineAfter),
		PresenceSweep:     env.Duration("PRESENCE_SWEEP_INTERVAL", shard.DefaultSweepInterval),
		HTTPAddr:          env.String("HTTP_ADDR", ":8080"),
		IngestMaxBody:     int64(env.Bytes("INGEST_MAX_BODY_BYTES", 1<<20)),
		IngestMaxInflated: int64(env.Bytes("INGEST_MAX_DECOMPRESSED_BYTES", 16<<20)),
		IngestReadTimeout: env.Duration("INGEST_READ_TIMEOUT", 10*time.Second),
		ClockSkewMax:      env.Duration("CLOCK_SKEW_MAX", 5*time.Minute),
		ClockSkewLog:      env.Duration("CLOCK_SKEW_LOG_INTERVAL", shard.DefaultClockSkewLogInterval),
		IdleTimeout:       env.Duration("HTTP_IDLE_TIMEOUT", 60*time.Second),
		WSClientBuffer:    env.Int("WS_CLIENT_BUFFER", 1024, 1),
		WSPingInterval:    env.Duration("WS_PING_INTERVAL", stream.DefaultPingInterval),
		WSWriteTimeout:    env.Duration("WS_WRITE_TIMEOUT", stream.DefaultWriteTimeout),
		WSMaxSubs:         env.Int("WS_MAX_SUBSCRIPTIONS", stream.DefaultMaxSubscriptions, 1),
		WSLogRate:         env.Rate("WS_LOG_RATE", stream.DefaultLogRate),
		FleetDeltas:       env.Duration("FLEET_DELTA_INTERVAL", stream.DefaultDeltaInterval),
		FleetSummary:      env.Duration("FLEET_SUMMARY_INTERVAL", stream.DefaultSummaryInterval),
		APIPageSize:       env.Int("API_PAGE_SIZE", api.DefaultPageSize, 1),
		APIDBTimeout:      env.Duration("API_DB_TIMEOUT", api.DefaultDBTimeout),
		APILogLimitMax:    env.Int("API_LOG_LIMIT_MAX", api.DefaultLogLimitMax, 1),
		HealthInterval:    env.Duration("HEALTH_CHECK_INTERVAL", obs.DefaultHealthInterval),
		WriteLagMax:       env.Duration("DB_WRITE_LAG_MAX", DefaultWriteLagMax),
		PprofAddr:         env.String("PPROF_ADDR", obs.DefaultPprofAddr),
		WSAllowedOrigins:  env.List("WS_ALLOWED_ORIGINS", []string{"localhost:3000", "127.0.0.1:3000"}),
		AlertRulesFile:    env.String("ALERT_RULES_FILE", "/config/alerts.yaml"),
		AlertPublish:      env.Duration("ALERT_PUBLISH_INTERVAL", shard.DefaultAlertPublishInterval),
		CommandTimeout:    env.Duration("COMMAND_TIMEOUT", commands.DefaultTimeout),
		CommandPollWait:   env.Duration("COMMAND_POLL_WAIT", commands.DefaultPollWait),
		CommandPollMax:    env.Duration("COMMAND_POLL_MAX_WAIT", commands.DefaultMaxPollWait),
		CommandSweep:      env.Duration("COMMAND_SWEEP_INTERVAL", commands.DefaultSweep),
		ShutdownTimeout:   env.Duration("SHUTDOWN_TIMEOUT", 10*time.Second),
		StartupTimeout:    env.Duration("STARTUP_TIMEOUT", DefaultStartupTimeout),
		LogLevel:          env.String("LOG_LEVEL", "info"),
		Seed:              env.Bool("SEED", true),
		SimSeed:           uint64(env.Int("SIM_SEED", 42, 0)), //nolint:gosec // G115: Int checks the minimum of 0.
		DroneCount:        env.Int("DRONE_COUNT", 1000, 0),
		DroneIDOffset:     env.Int("DRONE_ID_OFFSET", 0, 0),
		WarningAtStart:    env.List("WARNING_AT_START", gen.DefaultWarning),
	}
	var rateErr error
	if cfg.KernelLogRate, rateErr = simulator.ParseKernelLogRate(env.String("KERNEL_LOG_RATE", "1/s")); rateErr != nil {
		rateErr = fmt.Errorf("KERNEL_LOG_RATE: %w", rateErr)
	}
	err := errors.Join(env.Err(), rateErr)
	if ahead := time.Duration(cfg.Retention.Ahead-1) * time.Hour; cfg.ClockSkewMax > ahead {
		// The writer takes rows up to the start of the PARTITIONS_AHEAD-th
		// hour ahead; an item ingest lets through must fit before it.
		err = errors.Join(err, fmt.Errorf("CLOCK_SKEW_MAX=%v: want at most PARTITIONS_AHEAD-1 hours (%v)", cfg.ClockSkewMax, ahead))
	}
	if cfg.CommandPollWait > cfg.CommandPollMax {
		err = errors.Join(err, fmt.Errorf("COMMAND_POLL_WAIT=%v: want at most COMMAND_POLL_MAX_WAIT (%v)", cfg.CommandPollWait, cfg.CommandPollMax))
	}
	if cfg.PartitionUpkeep >= time.Hour {
		// The writer's window counts on partitions made within the last hour.
		err = errors.Join(err, fmt.Errorf("PARTITION_UPKEEP_INTERVAL=%v: want less than 1h", cfg.PartitionUpkeep))
	}
	if cfg.RollupWindow < cfg.RollupInterval+time.Minute {
		// Each minute must be recomputed at least once after it ends.
		err = errors.Join(err, fmt.Errorf("ROLLUP_WINDOW=%v: want at least ROLLUP_INTERVAL + 1m (%v)", cfg.RollupWindow, cfg.RollupInterval+time.Minute))
	}
	return cfg, err
}

// closeOrLog closes a component within timeout when run returns early, and
// logs what it could not finish: on a start that failed, the error run
// returns says why it failed, so this is the only place the loss would show.
// After a graceful shutdown the component is closed already and this returns
// at once (keep ctx's values, not its cancellation).
func closeOrLog(ctx context.Context, logger *slog.Logger, timeout time.Duration, name string, close func(context.Context) error) {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := close(closeCtx); err != nil {
		logger.Warn("not everything was written before exit", "component", name, "err", err)
	}
}

// countAlerts counts the alerts of every drone.
func countAlerts(byDrone map[string][]alerts.Alert) int {
	n := 0
	for _, a := range byDrone {
		n += len(a)
	}
	return n
}

func main() {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	logger, logErr := obs.NewLogger(os.Stdout, "server", cfg.LogLevel)
	if logErr != nil {
		logger, _ = obs.NewLogger(os.Stdout, "server", "")
		err = errors.Join(err, logErr)
	}
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	if err := runUntilSignal(logger, cfg); err != nil {
		logger.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// runUntilSignal runs until SIGTERM or Ctrl-C. It is separate from main so its
// deferred cleanup runs before main calls os.Exit.
func runUntilSignal(logger *slog.Logger, cfg Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return run(ctx, logger, cfg)
}

// The reasons /readyz gives for degraded health, besides the database not
// answering its ping.
const (
	ReasonWritesFailing  = "database writes failing"
	ReasonWritesBackedUp = "database writes backed up"
	ReasonWritesLagging  = "database writes lagging"
	ReasonShardsStalled  = "shard workers stalled"
)

// readyChecks are /readyz's conditions besides the database's ping: the
// writer's flushes failing, backed up or lagging over WriteLagMax, and a
// shard worker on one message for longer than HealthInterval.
func readyChecks(cfg Config, writer *store.Writer, shards *shard.Shards) []obs.Check {
	return []obs.Check{
		{Reason: ReasonWritesFailing, Failed: writer.Failing},
		{Reason: ReasonWritesBackedUp, Failed: writer.Full},
		{Reason: ReasonWritesLagging, Failed: func() bool { return writer.Lag() > cfg.WriteLagMax }},
		{Reason: ReasonShardsStalled, Failed: func() bool { return shards.Stalled(cfg.HealthInterval) }},
	}
}

// DefaultWriteLagMax is DB_WRITE_LAG_MAX's default: rows wait a flush
// interval (200 ms) and a write in the normal course of things.
const DefaultWriteLagMax = 10 * time.Second

// DefaultStartupTimeout is STARTUP_TIMEOUT's default: the seed takes about
// 10 s for 1,000 drones and a migration lock is given up after 15 s, so a
// start that takes minutes has a database that does not answer.
const DefaultStartupTimeout = 2 * time.Minute

// errStartupTimeout is why start-up gave up: STARTUP_TIMEOUT passed.
var errStartupTimeout = errors.New("start-up took longer than STARTUP_TIMEOUT")

// startErr returns err as it is, or with errStartupTimeout in front when the
// start-up deadline is what cut it short.
func startErr(startCtx context.Context, err error) error {
	if cause := context.Cause(startCtx); errors.Is(cause, errStartupTimeout) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

// newHandler wires the server's routes: ingest hands batches to shards,
// and writesBackedUp tells it when the database writer is full; the
// dashboard API reads the shards' views and the alert rules, and asks the
// database (db) for area searches, log backfill and alerts no longer open.
// readyz answers /readyz, for Compose and for the dashboard's health banner
// (so it lets the dashboard's origins in, as the API does).
func newHandler(cfg Config, logger *slog.Logger, broker *stream.Broker, shards *shard.Shards, rules []alerts.Rule, db apiDB,
	writesBackedUp func() bool, readyz http.Handler,
) (*http.ServeMux, *ingest.Handler) {
	ingester := &ingest.Handler{
		MaxBody: cfg.IngestMaxBody, MaxDecompressed: cfg.IngestMaxInflated, ReadTimeout: cfg.IngestReadTimeout,
		Router: shards, WritesBackedUp: writesBackedUp, Logger: logger,
		ClockSkewMax: cfg.ClockSkewMax, MaxAge: cfg.Retention.Telemetry, ReportTimeout: cfg.APIDBTimeout,
	}
	if db.commands != nil {
		// Command reports riding in batches take the same guarded updates.
		ingester.Reports = db.commands
	}
	mux := http.NewServeMux()
	mux.Handle("POST /v1/ingest", ingester)
	mux.Handle("/v1/agents/", commands.NewAgentHandler(db.commands, logger))
	if db.seedInfo != nil {
		mux.Handle("GET /v1/seed", seed.Handler(db.seedInfo, logger))
	}
	mux.Handle("GET /ws", broker)
	mux.Handle("/api/", api.New(api.Config{
		Fleet: shards, Rules: rules, Area: db.area, Resolved: db.resolved, Status: db.status, Logs: db.logs, Commands: db.commands, History: db.history,
		RawRetention: cfg.Retention.Telemetry, PageSize: cfg.APIPageSize, DBTimeout: cfg.APIDBTimeout, LogLimitMax: cfg.APILogLimitMax,
		AllowedOrigins: cfg.WSAllowedOrigins, Logger: logger,
	}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	// A plain GET: browsers send no preflight for it.
	mux.Handle("GET /readyz", api.CORS(cfg.WSAllowedOrigins, readyz))
	return mux, ingester
}

// run loads the alert rules and brings the database schema up to date, then
// serves until ctx is canceled and shuts down within cfg.ShutdownTimeout.
func run(ctx context.Context, logger *slog.Logger, cfg Config) error {
	// A bad rule file stops the server before it touches anything else.
	rules, err := alerts.LoadFile(cfg.AlertRulesFile)
	if err != nil {
		return err
	}
	logger.Info("alert rules loaded", "file", cfg.AlertRulesFile, "rules", len(rules))
	pool, err := store.OpenPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	// Start-up (the schema, the partitions, the seed and the stored drones)
	// must finish within StartupTimeout: a database that accepts connections
	// but never answers would otherwise hold the server here for good,
	// unhealthy to Compose but never restarted.
	startCtx, endStart := context.WithTimeoutCause(ctx, cfg.StartupTimeout, errStartupTimeout)
	defer endStart()
	if err = store.MigrateUp(startCtx, cfg.DatabaseURL); err != nil {
		return startErr(startCtx, err)
	}
	logger.Info("database schema up to date")
	// Partitions for the whole retention window and the hours ahead exist
	// before ingest opens; the writer sends only rows they cover.
	coverage := store.NewCoverage()
	keeper := &store.PartitionKeeper{
		Pool: pool, Retention: cfg.Retention, Interval: cfg.PartitionUpkeep, LockTimeout: cfg.PartitionLock,
		Clock: clock.Real(), Logger: logger, Coverage: coverage,
	}
	now := time.Now()
	if err = keeper.Upkeep(startCtx, now); err != nil {
		// Ingest needs the partitions made; old ones that could not be
		// dropped (a lock held elsewhere) can wait for the next pass.
		if !coverage.CoversAll(now) {
			return startErr(startCtx, err)
		}
		logger.Warn("store: old partitions not dropped yet", "err", err)
	}
	// The seeded Offline drones start Offline on the start that seeds them,
	// so the demo shows them at once; any later start marks every drone
	// UNKNOWN until it reports or stays silent (central server design,
	// "Server restart").
	startOffline := map[string]bool{}
	if cfg.Seed {
		// Before the drones load: the seeded ones load with the rest.
		var seeded bool
		seeded, err = seed.Load(startCtx, pool, seed.Config{Gen: gen.Config{
			Seed: cfg.SimSeed, DroneCount: cfg.DroneCount, IDOffset: cfg.DroneIDOffset, End: now, Rules: rules, CommandTimeout: cfg.CommandTimeout,
			KernelRate: cfg.KernelLogRate, Warning: cfg.WarningAtStart,
			History: cfg.seedShape.History, Recent: cfg.seedShape.Recent, OfflineFor: cfg.seedShape.OfflineFor, Episodes: cfg.seedShape.Episodes,
		}, Coverage: coverage, Logger: logger})
		if err != nil {
			return startErr(startCtx, err)
		}
		if seeded {
			for _, id := range gen.OfflineIDs() {
				startOffline[id] = true
			}
		}
	}
	keeperCtx, stopKeeper := context.WithCancel(ctx)
	keeperDone := make(chan struct{})
	go func() { keeper.Run(keeperCtx); close(keeperDone) }()
	defer func() { stopKeeper(); <-keeperDone }()
	// telemetry_1m follows raw telemetry, late frames included.
	rollup := &store.Rollup{
		Pool: pool, Interval: cfg.RollupInterval, Window: cfg.RollupWindow, Retention: cfg.RollupRetention,
		MaxCatchUp: cfg.Retention.Telemetry, ClockSkewMax: cfg.ClockSkewMax, Clock: clock.Real(), Logger: logger,
	}
	rollupCtx, stopRollup := context.WithCancel(ctx)
	rollupDone := make(chan struct{})
	go func() { rollup.Run(rollupCtx); close(rollupDone) }()
	defer func() { stopRollup(); <-rollupDone }()

	// Alerts and commands are kept EVENT_RETENTION after they end.
	events := &store.EventRetention{Pool: pool, Retention: cfg.EventRetention, Interval: cfg.EventInterval, Clock: clock.Real(), Logger: logger}
	eventsCtx, stopEvents := context.WithCancel(ctx)
	eventsDone := make(chan struct{})
	go func() { events.Run(eventsCtx); close(eventsDone) }()
	defer func() { stopEvents(); <-eventsDone }()

	writerCfg := cfg.Writer
	writerCfg.Retention = cfg.Retention
	writerCfg.Coverage = coverage
	writerCfg.LateAfter = rollup.LateAfter()
	writerCfg.Logger = logger
	writer := store.NewWriter(pool, writerCfg)
	writer.Start(ctx)
	// Stops the writer when run returns early; after a graceful shutdown it
	// is already closed and this returns at once.
	defer closeOrLog(ctx, logger, cfg.ShutdownTimeout, "row writer", writer.Close)

	drones := store.NewDroneWriter(pool, cfg.Writer.FlushInterval, logger)
	drones.Start(ctx)
	defer closeOrLog(ctx, logger, cfg.ShutdownTimeout, "drone writer", drones.Close)

	alertWriter := store.NewAlertWriter(pool, cfg.Writer.FlushInterval, logger)

	// Every drone the database knows starts UNKNOWN with its stored state
	// and open alerts, before any batch can arrive.
	stored, err := store.LoadDrones(startCtx, pool)
	if err != nil {
		return startErr(startCtx, err)
	}
	open, err := store.LoadOpenAlerts(startCtx, pool)
	if err != nil {
		return startErr(startCtx, err)
	}
	endStart() // loaded: from here on everything runs on ctx
	logger.Info("drones loaded", "drones", len(stored), "open_alerts", countAlerts(open))
	broker := stream.New(stream.Config{
		ClientBuffer: cfg.WSClientBuffer, AllowedOrigins: cfg.WSAllowedOrigins, PingInterval: cfg.WSPingInterval,
		WriteTimeout: cfg.WSWriteTimeout, MaxSubscriptions: cfg.WSMaxSubs, LogRate: cfg.WSLogRate, Logger: logger,
	})
	// The fleet feed coalesces the shards' drone deltas and adds the
	// summary, which it reads from the shards it feeds. The metrics read
	// the components when scraped, once serving has begun: all are made by then.
	var shards *shard.Shards
	var ingester *ingest.Handler
	var db apiDB
	ruleIDs := make([]string, len(rules))
	for i, r := range rules {
		ruleIDs[i] = r.ID
	}
	metrics := obsmetrics.New(obsmetrics.Sources{
		Ingest: func() ingest.Stats { return ingester.Stats() }, Shards: func() shard.Stats { return shards.Stats() },
		InboxDepths: func() []int { return shards.InboxDepths() }, Summary: func() shard.FleetSummary { return shards.Summary() },
		OpenAlerts: func() []alerts.Alert { return shards.OpenAlerts() }, Writer: writer.Stats, WriterLags: writer.Lags,
		Commands: func() commands.Stats { return db.commands.Stats() }, Stream: broker.Stats, Rules: ruleIDs,
	})
	feed := stream.NewFleetFeed(broker, stream.FleetConfig{
		DeltaInterval: cfg.FleetDeltas, SummaryInterval: cfg.FleetSummary, Summary: func() any { return shards.Summary() },
	})
	shards = shard.New(shard.Config{
		Count: cfg.ShardCount, Inbox: cfg.ShardInbox, StaleAfter: cfg.StaleAfter, DedupKeys: cfg.DedupKeys,
		RowInterval: cfg.DroneRowInterval, ClockSkewLogInterval: cfg.ClockSkewLog, OfflineAfter: cfg.OfflineAfter, SweepInterval: cfg.PresenceSweep,
		Known: knownDrones(stored, open, startOffline), Rules: rules, AlertPublishInterval: cfg.AlertPublish,
		Sink: storeSink{rows: writer, drones: drones, alerts: alertWriter}, Publisher: feed,
		ProcessTime: metrics.ObserveShardProcess, Clock: clock.Real(), Logger: logger,
	})
	// An alert insert that meets another open alert hands that one to the
	// shards to adopt. Started after the shards; stopped after them, so it
	// writes what they changed last.
	alertWriter.Conflict = shards.Adopt
	alertWriter.Start(ctx)
	defer closeOrLog(ctx, logger, cfg.ShutdownTimeout, "alert writer", alertWriter.Close)
	// The feed outlives ctx: it stops after the shards (deferred first, so
	// it runs last). Its final flush may find the clients already closed;
	// they reload /api/drones when they reconnect.
	feedCtx, stopFeed := context.WithCancel(context.WithoutCancel(ctx))
	feedDone := make(chan struct{})
	go func() { feed.Run(feedCtx); close(feedDone) }()
	defer func() { stopFeed(); <-feedDone }()

	// Stops the workers when run returns early; after a graceful shutdown
	// they have stopped already. Deferred after the writer's, so it runs first.
	defer closeOrLog(ctx, logger, cfg.ShutdownTimeout, "shards", shards.Close)

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.HTTPAddr, err)
	}
	// The profiler has a port of its own, which Compose does not publish.
	if cfg.PprofAddr != "" {
		var debugLn net.Listener
		if debugLn, err = lc.Listen(ctx, "tcp", cfg.PprofAddr); err != nil {
			_ = ln.Close()
			return fmt.Errorf("listen on %s: %w", cfg.PprofAddr, err)
		}
		debug := &http.Server{Handler: obs.DebugHandler(), ReadHeaderTimeout: obs.ReadHeaderTimeout, IdleTimeout: cfg.IdleTimeout}
		debugDone := make(chan struct{})
		go func() { _ = debug.Serve(debugLn); close(debugDone) }()
		defer func() { _ = debug.Close(); <-debugDone }()
		logger.Info("pprof listening", "addr", debugLn.Addr().String())
	}
	db = apiDB{
		area: func(ctx context.Context, b store.Box) ([]string, error) { return store.DronesInBox(ctx, pool, b) },
		seedInfo: func(ctx context.Context) (store.SeedInfo, bool, error) {
			return store.LoadSeedInfo(ctx, pool)
		},
		logs: func(ctx context.Context, q store.LogQuery) ([]store.StoredLog, error) {
			return store.ReadLogs(ctx, pool, q)
		},
		history: func(ctx context.Context, q store.HistoryQuery) ([]store.HistoryPoint, error) {
			return store.ReadHistory(ctx, pool, q)
		},
		resolved: func(ctx context.Context, q store.AlertPage) ([]alerts.Alert, error) {
			return store.ReadResolvedAlerts(ctx, pool, q)
		},
		status: func(ctx context.Context, id string) (alerts.Status, bool, error) {
			return store.AlertStatus(ctx, pool, id)
		},
		commands: commands.New(commands.Config{
			Store: store.Commands{DB: pool}, Publisher: broker, Timeout: cfg.CommandTimeout,
			PollWait: cfg.CommandPollWait, MaxPollWait: cfg.CommandPollMax, QueryTimeout: cfg.APIDBTimeout,
			SweepInterval: cfg.CommandSweep, Clock: clock.Real(), Logger: logger,
		}),
	}
	// Commands past their deadline time out until the HTTP server has
	// stopped (no report can arrive after), or run returns early.
	sweepCtx, cancelSweeper := context.WithCancel(context.WithoutCancel(ctx))
	sweeperDone := make(chan struct{})
	go func() { db.commands.RunSweeper(sweepCtx); close(sweeperDone) }()
	stopSweeper := sync.OnceFunc(func() { cancelSweeper(); <-sweeperDone })
	defer stopSweeper()
	// The shards loaded every drone and open alert before they were made:
	// ready from the start of serving until shutdown begins. Meanwhile it is
	// degraded while the database cannot be reached or its writes fail or
	// back up: live state carries on in memory, and ingest answers 503 once
	// the writer is full.
	var ready atomic.Bool
	ready.Store(true)
	// The health check's ping has a connection of its own: a busy pool is
	// not a database that does not answer.
	pinger := store.NewPinger(cfg.DatabaseURL)
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
		defer cancel()
		pinger.Close(closeCtx)
	}()
	health := obs.NewHealth(obs.HealthConfig{
		Ping: pinger.Ping, Interval: cfg.HealthInterval, Ready: ready.Load, Logger: logger,
		Checks: readyChecks(cfg, writer, shards),
	})
	healthCtx, stopHealth := context.WithCancel(ctx)
	healthDone := make(chan struct{})
	go func() { health.Run(healthCtx); close(healthDone) }()
	defer func() { stopHealth(); <-healthDone }()
	var mux *http.ServeMux
	mux, ingester = newHandler(cfg, logger, broker, shards, rules, db, writer.Full, health)
	mux.Handle("GET /metrics", metrics.Handler())
	// No ReadTimeout or WriteTimeout: they would cut off WebSockets. The ingest
	// handler bounds its own body read instead.
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: obs.ReadHeaderTimeout, IdleTimeout: cfg.IdleTimeout}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	logger.Info("ready", "addr", ln.Addr().String())

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	logger.Info("shutting down", "reason", context.Cause(ctx).Error())
	ready.Store(false)
	// Agents keep what they have not had accepted and resend it later.
	ingester.Drain()
	// Waiting long-polls answer at once with no commands, so they do not
	// hold the HTTP server's shutdown; the agents ask again.
	db.commands.Stop()

	// ctx is already canceled; keep its values but not its cancellation.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
	defer cancel()
	// WebSockets are hijacked, so Shutdown does not close them; close them
	// alongside it, within the same deadline.
	closed := make(chan struct{})
	go func() {
		broker.Close(shutdownCtx)
		close(closed)
	}()
	// Once the HTTP server has stopped no batch arrives any more: the shards
	// finish their inboxes, then the writers, side by side, write what they
	// queued.
	shutdownErr := srv.Shutdown(shutdownCtx)
	stopSweeper()
	shutdownErr = errors.Join(shutdownErr, shards.Close(shutdownCtx))
	var droneErr, alertErr error
	var writers sync.WaitGroup
	writers.Go(func() { droneErr = drones.Close(shutdownCtx) })
	writers.Go(func() { alertErr = alertWriter.Close(shutdownCtx) })
	shutdownErr = errors.Join(shutdownErr, writer.Close(shutdownCtx))
	writers.Wait()
	shutdownErr = errors.Join(shutdownErr, droneErr, alertErr)
	<-closed
	if err := shutdownErr; err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}
