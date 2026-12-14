package records

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
)

// schema is applied on first use. One row per (aijob_uid, attempt).
const schema = `
CREATE TABLE IF NOT EXISTS attempt_records (
    aijob_uid          text        NOT NULL,
    attempt            integer     NOT NULL,
    namespace          text        NOT NULL,
    name               text        NOT NULL,
    tenant_id          text        NOT NULL,
    user_id            text        NOT NULL DEFAULT '',
    workload_type      text        NOT NULL,
    commit_sha         text        NOT NULL DEFAULT '',
    config_hash        text        NOT NULL,
    image              text        NOT NULL,
    image_digest       text        NOT NULL DEFAULT '',
    node               text        NOT NULL DEFAULT '',
    result             text        NOT NULL,
    reason             text        NOT NULL,
    started_at         timestamptz,
    ended_at           timestamptz,
    metrics            jsonb       NOT NULL DEFAULT '{}',
    checkpoint_path    text        NOT NULL DEFAULT '',
    resumed_from_epoch integer,
    last_epoch         integer,
    recorded_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (aijob_uid, attempt)
);
CREATE INDEX IF NOT EXISTS attempt_records_tenant ON attempt_records (tenant_id, ended_at);
`

const upsert = `
INSERT INTO attempt_records (aijob_uid, attempt, namespace, name, tenant_id, user_id, workload_type,
    commit_sha, config_hash, image, image_digest, node, result, reason, started_at, ended_at,
    metrics, checkpoint_path, resumed_from_epoch, last_epoch)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
ON CONFLICT (aijob_uid, attempt) DO UPDATE SET
    namespace = EXCLUDED.namespace, name = EXCLUDED.name, tenant_id = EXCLUDED.tenant_id,
    user_id = EXCLUDED.user_id, workload_type = EXCLUDED.workload_type, commit_sha = EXCLUDED.commit_sha,
    config_hash = EXCLUDED.config_hash, image = EXCLUDED.image, image_digest = EXCLUDED.image_digest,
    node = EXCLUDED.node, result = EXCLUDED.result, reason = EXCLUDED.reason,
    started_at = EXCLUDED.started_at, ended_at = EXCLUDED.ended_at, metrics = EXCLUDED.metrics,
    checkpoint_path = EXCLUDED.checkpoint_path, resumed_from_epoch = EXCLUDED.resumed_from_epoch,
    last_epoch = EXCLUDED.last_epoch, recorded_at = now()`

// Postgres is the PostgreSQL Store. The pool connects lazily, so the
// manager starts even while the database is down; writes fail until it is
// up and the reconciler reports RecordsSynced=False meanwhile.
type Postgres struct {
	pool *pgxpool.Pool

	mu       sync.Mutex
	migrated bool
}

// OpenPostgres creates a pool. An empty dsn uses the standard libpq
// environment variables (PGHOST, PGUSER, PGPASSWORD, PGDATABASE,
// PGSSLMODE), which the manager gets from a Secret.
func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Postgres{pool: pool}, nil
}

func (p *Postgres) Close() { p.pool.Close() }

func (p *Postgres) migrate(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.migrated {
		return nil
	}
	if _, err := p.pool.Exec(ctx, schema); err != nil {
		return err
	}
	p.migrated = true
	return nil
}

func (p *Postgres) UpsertAttempt(ctx context.Context, r AttemptRecord) error {
	if err := p.migrate(ctx); err != nil {
		return err
	}
	metrics, err := json.Marshal(r.Metrics)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, upsert, r.AIJobUID, r.Attempt, r.Namespace, r.Name, r.TenantID, r.UserID,
		r.WorkloadType, r.CommitSHA, r.ConfigHash, r.Image, r.ImageDigest, r.Node, r.Result, r.Reason,
		r.StartedAt, r.EndedAt, metrics, r.CheckpointPath, r.ResumedFromEpoch, r.LastEpoch)
	return err
}

func (p *Postgres) ListByJob(ctx context.Context, uid string) ([]AttemptRecord, error) {
	if err := p.migrate(ctx); err != nil {
		return nil, err
	}
	rows, err := p.pool.Query(ctx, `SELECT aijob_uid, attempt, namespace, name, tenant_id, user_id, workload_type,
        commit_sha, config_hash, image, image_digest, node, result, reason, started_at, ended_at, metrics,
        checkpoint_path, resumed_from_epoch, last_epoch FROM attempt_records WHERE aijob_uid = $1 ORDER BY attempt`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttemptRecord
	for rows.Next() {
		var r AttemptRecord
		var metrics []byte
		if err := rows.Scan(&r.AIJobUID, &r.Attempt, &r.Namespace, &r.Name, &r.TenantID, &r.UserID, &r.WorkloadType,
			&r.CommitSHA, &r.ConfigHash, &r.Image, &r.ImageDigest, &r.Node, &r.Result, &r.Reason, &r.StartedAt,
			&r.EndedAt, &metrics, &r.CheckpointPath, &r.ResumedFromEpoch, &r.LastEpoch); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(metrics, &r.Metrics); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
