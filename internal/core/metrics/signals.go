package metrics

import "math"

// Signal names one value worth watching.
type Signal string

const (
	Up                Signal = "up"
	Connections       Signal = "connections"
	ConnectionsPct    Signal = "connections_pct"
	TPS               Signal = "tps"
	LagSeconds        Signal = "lag_seconds"
	LagBytes          Signal = "lag_bytes"
	ArchiveFailing    Signal = "archive_failing"
	WALReady          Signal = "wal_ready"
	WALBytes          Signal = "wal_bytes"
	DatabaseBytes     Signal = "database_bytes"
	SlotRetainedBytes Signal = "slot_retained_bytes"
	MaxTxSeconds      Signal = "max_tx_seconds"
	XIDAge            Signal = "xid_age"
	CacheHitPct       Signal = "cache_hit_pct"
	DeadlocksPerMin   Signal = "deadlocks_per_min"
	TempBytesPerSec   Signal = "temp_bytes_per_sec"
	CheckpointsReqPct Signal = "checkpoints_req_pct"
	DiskUsedPct       Signal = "disk_used_pct"
)

// Unit says how to show a value.
type Unit string

const (
	UnitBool    Unit = "bool"
	UnitCount   Unit = "count"
	UnitPercent Unit = "percent"
	UnitPerSec  Unit = "per_sec"
	UnitPerMin  Unit = "per_min"
	UnitSeconds Unit = "seconds"
	UnitBytes   Unit = "bytes"
	UnitBytesPS Unit = "bytes_per_sec"
)

// Level grades a value.
type Level string

const (
	OK       Level = "ok"
	Warning  Level = "warning"
	Critical Level = "critical"
	Unknown  Level = ""
)

// Rank orders levels: Unknown < OK < Warning < Critical.
func (l Level) Rank() int {
	switch l {
	case OK:
		return 1
	case Warning:
		return 2
	case Critical:
		return 3
	}
	return 0
}

// Worse returns the worse of two levels.
func Worse(a, b Level) Level {
	if b.Rank() > a.Rank() {
		return b
	}
	return a
}

// Definition describes a signal: what it is, its unit and its thresholds.
type Definition struct {
	Signal Signal `json:"signal"`
	Title  string `json:"title"`
	Help   string `json:"help"`
	Unit   Unit   `json:"unit"`
	// Below is true when low values are bad (cache hit ratio, up).
	Below bool `json:"below,omitempty"`
	// Warn and Crit are the thresholds; nil means none.
	Warn *float64 `json:"warn,omitempty"`
	Crit *float64 `json:"crit,omitempty"`
	// Role limits where the signal exists: "primary", "replica" or "" for both.
	Role string `json:"role,omitempty"`
	// Rate is true when the value needs two samples.
	Rate bool `json:"rate,omitempty"`
	// Additive signals add up across instances for the cluster's value
	// (TPS, connections); the others take the worst instance.
	Additive bool `json:"additive,omitempty"`
}

// Grade rates a value against the definition's thresholds.
func (d Definition) Grade(v float64) Level {
	if math.IsNaN(v) {
		return Unknown
	}
	past := func(t *float64) bool {
		if t == nil {
			return false
		}
		if d.Below {
			return v < *t
		}
		return v > *t
	}
	switch {
	case past(d.Crit):
		return Critical
	case past(d.Warn):
		return Warning
	}
	return OK
}

func f(v float64) *float64 { return &v }

const gib = 1 << 30

// Definitions lists every signal in display order. Thresholds are starting
// points from CNPG's sample alerts and common practice, not tuned values.
var Definitions = []Definition{
	{Signal: Up, Title: "Postgres up", Unit: UnitBool, Below: true, Crit: f(1),
		Help: "The exporter could reach PostgreSQL on this instance."},
	{Signal: LagSeconds, Title: "Replication lag", Unit: UnitSeconds, Warn: f(30), Crit: f(300), Role: "replica",
		Help: "Seconds since the last replayed transaction, when the replica is behind (cnpg_pg_replication_lag)."},
	{Signal: LagBytes, Title: "Replay lag (bytes)", Unit: UnitBytes, Warn: f(1 * gib), Crit: f(4 * gib), Role: "primary",
		Help: "WAL the slowest standby still has to replay, seen from the primary (cnpg_pg_stat_replication_replay_diff_bytes)."},
	{Signal: ConnectionsPct, Title: "Connections used", Unit: UnitPercent, Warn: f(80), Crit: f(95),
		Help: "Backends as a share of max_connections."},
	{Additive: true, Signal: Connections, Title: "Connections", Unit: UnitCount,
		Help: "Client backends by count (cnpg_backends_total)."},
	{Additive: true, Signal: TPS, Title: "Transactions/s", Unit: UnitPerSec, Rate: true,
		Help: "Commits plus rollbacks per second, all databases (pg_stat_database)."},
	{Signal: ArchiveFailing, Title: "WAL archiving failing", Unit: UnitBool, Crit: f(0.5), Role: "primary",
		Help: "The last archive attempt failed (pg_stat_archiver): point-in-time recovery is at risk."},
	{Signal: WALReady, Title: "WAL waiting to archive", Unit: UnitCount, Warn: f(10), Crit: f(100), Role: "primary",
		Help: "WAL segments marked ready but not yet archived."},
	{Signal: DiskUsedPct, Title: "Volume used", Unit: UnitPercent, Warn: f(80), Crit: f(90),
		Help: "Fullest of the instance's volumes (PGDATA, WAL, tablespaces) from kubelet volume stats; needs a Prometheus-compatible backend."},
	{Signal: WALBytes, Title: "WAL on disk", Unit: UnitBytes,
		Help: "Size of pg_wal (cnpg_collector_pg_wal size)."},
	{Signal: DatabaseBytes, Title: "Database size", Unit: UnitBytes,
		Help: "Sum of all database sizes (cnpg_pg_database_size_bytes)."},
	{Signal: SlotRetainedBytes, Title: "WAL held by inactive slots", Unit: UnitBytes, Warn: f(1 * gib), Crit: f(10 * gib),
		Help: "The most WAL any inactive replication slot keeps; it grows until the disk fills."},
	{Signal: MaxTxSeconds, Title: "Longest transaction", Unit: UnitSeconds, Warn: f(300), Crit: f(3600),
		Help: "Age of the oldest open transaction; long ones block vacuum and hold locks."},
	{Signal: XIDAge, Title: "Transaction ID age", Unit: UnitCount, Warn: f(1e9), Crit: f(1.5e9),
		Help: "Oldest unfrozen XID age of any database; PostgreSQL stops at about 2.1 billion."},
	{Signal: CacheHitPct, Title: "Cache hit ratio", Unit: UnitPercent, Below: true, Warn: f(95), Rate: true,
		Help: "Blocks found in shared buffers over the last interval."},
	{Additive: true, Signal: DeadlocksPerMin, Title: "Deadlocks/min", Unit: UnitPerMin, Warn: f(0), Rate: true,
		Help: "Deadlocks detected per minute, all databases."},
	{Additive: true, Signal: TempBytesPerSec, Title: "Temp file writes", Unit: UnitBytesPS, Rate: true,
		Help: "Bytes written to temporary files per second; a sign work_mem is too small."},
	{Signal: CheckpointsReqPct, Title: "Requested checkpoints", Unit: UnitPercent, Warn: f(50), Role: "primary",
		Help: "Checkpoints forced by WAL volume as a share of all checkpoints since start; high means max_wal_size is small."},
}

// Lookup returns a signal's definition.
func Lookup(s Signal) (Definition, bool) {
	for _, d := range Definitions {
		if d.Signal == s {
			return d, true
		}
	}
	return Definition{}, false
}

// Counters are cumulative values kept to compute rates.
type Counters struct {
	Commits   float64 `json:"commits"`
	Rollbacks float64 `json:"rollbacks"`
	BlksHit   float64 `json:"blksHit"`
	BlksRead  float64 `json:"blksRead"`
	Deadlocks float64 `json:"deadlocks"`
	TempBytes float64 `json:"tempBytes"`
	ok        bool
}

// Exporter metric names this package reads.
const (
	mUp            = "cnpg_collector_up"
	mBackends      = "cnpg_backends_total"
	mMaxTx         = "cnpg_backends_max_tx_duration_seconds"
	mSettings      = "cnpg_pg_settings_setting"
	mInRecovery    = "cnpg_pg_replication_in_recovery"
	mLag           = "cnpg_pg_replication_lag"
	mReplayBytes   = "cnpg_pg_stat_replication_replay_diff_bytes"
	mSinceArchive  = "cnpg_pg_stat_archiver_seconds_since_last_archival"
	mSinceFailure  = "cnpg_pg_stat_archiver_seconds_since_last_failure"
	mArchiveStatus = "cnpg_collector_pg_wal_archive_status"
	mWAL           = "cnpg_collector_pg_wal"
	mDBSize        = "cnpg_pg_database_size_bytes"
	mXIDAge        = "cnpg_pg_database_xid_age"
	mSlotActive    = "cnpg_pg_replication_slots_active"
	mSlotLag       = "cnpg_pg_replication_slots_pg_wal_lsn_diff"
	mCommits       = "cnpg_pg_stat_database_xact_commit"
	mRollbacks     = "cnpg_pg_stat_database_xact_rollback"
	mBlksHit       = "cnpg_pg_stat_database_blks_hit"
	mBlksRead      = "cnpg_pg_stat_database_blks_read"
	mDeadlocks     = "cnpg_pg_stat_database_deadlocks"
	mTempBytes     = "cnpg_pg_stat_database_temp_bytes"
	mCkptReq       = "cnpg_pg_stat_checkpointer_checkpoints_req"
	mCkptTimed     = "cnpg_pg_stat_checkpointer_checkpoints_timed"
	mBgCkptReq     = "cnpg_pg_stat_bgwriter_checkpoints_req"
	mBgCkptTimed   = "cnpg_pg_stat_bgwriter_checkpoints_timed"

	// VolumeUsed and VolumeCapacity carry kubelet volume stats for the
	// instance's PVCs, labelled "pvc". The exporter has none; a query
	// backend fills them in from kubelet_volume_stats_*.
	VolumeUsed     = "cnpg_admin_volume_used_bytes"
	VolumeCapacity = "cnpg_admin_volume_capacity_bytes"
)

// MetricNames lists every raw metric a Source must provide, for query
// backends that fetch one name at a time.
func MetricNames() []string {
	return []string{mUp, mBackends, mMaxTx, mSettings, mInRecovery, mLag, mReplayBytes,
		mSinceArchive, mSinceFailure, mArchiveStatus, mWAL, mDBSize, mXIDAge, mSlotActive,
		mSlotLag, mCommits, mRollbacks, mBlksHit, mBlksRead, mDeadlocks, mTempBytes,
		mCkptReq, mCkptTimed, mBgCkptReq, mBgCkptTimed}
}

// gauges computes the signals that need one sample. role is "primary" or
// "replica"; a signal for the other role is left out.
func gauges(r Raw, role string) map[Signal]float64 {
	out := map[Signal]float64{}
	set := func(s Signal, v float64, ok bool) {
		if ok && !math.IsNaN(v) && !math.IsInf(v, 0) {
			out[s] = v
		}
	}
	up, ok := r.Max(mUp, nil)
	set(Up, up, ok)
	if ok && up < 1 {
		return out // PostgreSQL is down: the query metrics are stale or absent
	}
	conns, ok := r.Sum(mBackends, nil)
	set(Connections, conns, ok)
	if maxc, ok2 := r.Max(mSettings, map[string]string{"name": "max_connections"}); ok && ok2 && maxc > 0 {
		set(ConnectionsPct, 100*conns/maxc, true)
	}
	if role == "replica" {
		v, ok := r.Max(mLag, nil)
		set(LagSeconds, v, ok)
	} else {
		v, ok := r.Max(mReplayBytes, nil)
		if !ok && len(r[mInRecovery]) > 0 {
			v, ok = 0, true // a primary with no standbys connected has no lag
		}
		set(LagBytes, v, ok)
		since, ok1 := r.Max(mSinceArchive, nil)
		failure, ok2 := r.Max(mSinceFailure, nil)
		if ok1 && ok2 {
			failing := failure >= 0 && (since < 0 || failure < since)
			set(ArchiveFailing, b2f(failing), true)
		}
		v, ok = r.Max(mArchiveStatus, map[string]string{"value": "ready"})
		set(WALReady, v, ok)
		req, ok1 := r.Sum(mCkptReq, nil)
		timed, ok2 := r.Sum(mCkptTimed, nil)
		if !ok1 || !ok2 {
			req, ok1 = r.Sum(mBgCkptReq, nil)
			timed, ok2 = r.Sum(mBgCkptTimed, nil)
		}
		if ok1 && ok2 && req+timed > 0 {
			set(CheckpointsReqPct, 100*req/(req+timed), true)
		}
	}
	v, ok := r.Max(mWAL, map[string]string{"value": "size"})
	set(WALBytes, v, ok)
	v, ok = r.Sum(mDBSize, nil)
	set(DatabaseBytes, v, ok)
	v, ok = r.Max(mMaxTx, nil)
	set(MaxTxSeconds, v, ok)
	v, ok = r.Max(mXIDAge, nil)
	set(XIDAge, v, ok)
	if pct, ok := volumePct(r); ok {
		set(DiskUsedPct, pct, true)
	}
	if len(r[mSlotLag]) > 0 {
		set(SlotRetainedBytes, inactiveSlotBytes(r), true)
	}
	return out
}

// volumePct is the fullest volume's used share.
func volumePct(r Raw) (float64, bool) {
	capacity := map[string]float64{}
	for _, s := range r[VolumeCapacity] {
		capacity[s.Labels["pvc"]] = s.Value
	}
	worst, found := 0.0, false
	for _, s := range r[VolumeUsed] {
		if c := capacity[s.Labels["pvc"]]; c > 0 {
			worst, found = math.Max(worst, 100*s.Value/c), true
		}
	}
	return worst, found
}

// inactiveSlotBytes is the most WAL any inactive slot retains. A slot
// whose "active" series is missing is skipped rather than guessed.
func inactiveSlotBytes(r Raw) float64 {
	inactive := map[string]bool{}
	for _, s := range r[mSlotActive] {
		inactive[s.Labels["slot_name"]] = s.Value == 0
	}
	worst := 0.0
	for _, s := range r[mSlotLag] {
		if inactive[s.Labels["slot_name"]] && s.Value > worst {
			worst = s.Value
		}
	}
	return worst
}

func counters(r Raw) Counters {
	var c Counters
	var ok bool
	c.Commits, ok = r.Sum(mCommits, nil)
	c.Rollbacks, _ = r.Sum(mRollbacks, nil)
	c.BlksHit, _ = r.Sum(mBlksHit, nil)
	c.BlksRead, _ = r.Sum(mBlksRead, nil)
	c.Deadlocks, _ = r.Sum(mDeadlocks, nil)
	c.TempBytes, _ = r.Sum(mTempBytes, nil)
	c.ok = ok
	return c
}

// rates computes the per-second signals between two counter readings
// taken seconds apart. A counter that went down (stats reset, restart)
// gives no value.
func rates(prev, cur Counters, seconds float64) map[Signal]float64 {
	out := map[Signal]float64{}
	if !prev.ok || !cur.ok || seconds <= 0 {
		return out
	}
	d := func(a, b float64) (float64, bool) { return b - a, b >= a }
	commits, ok1 := d(prev.Commits, cur.Commits)
	rollbacks, ok2 := d(prev.Rollbacks, cur.Rollbacks)
	if ok1 && ok2 {
		out[TPS] = (commits + rollbacks) / seconds
	}
	hit, ok1 := d(prev.BlksHit, cur.BlksHit)
	read, ok2 := d(prev.BlksRead, cur.BlksRead)
	if ok1 && ok2 && hit+read >= 100 {
		out[CacheHitPct] = 100 * hit / (hit + read)
	}
	if v, ok := d(prev.Deadlocks, cur.Deadlocks); ok {
		out[DeadlocksPerMin] = 60 * v / seconds
	}
	if v, ok := d(prev.TempBytes, cur.TempBytes); ok {
		out[TempBytesPerSec] = v / seconds
	}
	return out
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
