// Package records stores one experiment record per finished attempt
// (ADR-0009). A record is a projection of the AIJob status: it can always
// be rebuilt from status, and writing it twice gives the same row.
//
// Personal data is kept to a minimum: the tenant ID, a self-declared user
// ID (not authenticated) and the commit SHA. No names, e-mail addresses or
// git author fields are stored.
package records

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"sync"
	"time"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
)

// AttemptRecord is one row: one attempt of one AIJob.
type AttemptRecord struct {
	AIJobUID     string
	Attempt      int32
	Namespace    string
	Name         string
	TenantID     string
	UserID       string // self-declared, may be empty
	WorkloadType string
	CommitSHA    string
	ConfigHash   string // sha256 of the job's configuration (see ConfigHash)
	Image        string
	ImageDigest  string
	Node         string
	Result       string // Succeeded or Failed
	Reason       string // reason code
	StartedAt    *time.Time
	EndedAt      *time.Time
	Metrics      map[string]float64
	// CheckpointPath is the job's directory on the tenant's checkpoint
	// volume (subPath), empty if checkpoints are off.
	CheckpointPath   string
	ResumedFromEpoch *int32
	LastEpoch        *int32
}

// Store keeps records. UpsertAttempt is idempotent: the key is (AIJobUID,
// Attempt), so retrying after a crash or an error rewrites the same row.
type Store interface {
	UpsertAttempt(ctx context.Context, r AttemptRecord) error
	ListByJob(ctx context.Context, aijobUID string) ([]AttemptRecord, error)
}

// FromStatus builds the record of attempt a of aj.
func FromStatus(aj *v1alpha1.AIJob, a *v1alpha1.AttemptStatus, tenant, checkpointPath string) AttemptRecord {
	r := AttemptRecord{
		AIJobUID:         string(aj.UID),
		Attempt:          a.Index,
		Namespace:        aj.Namespace,
		Name:             aj.Name,
		TenantID:         tenant,
		UserID:           aj.Annotations[v1alpha1.AnnotationUserID],
		WorkloadType:     string(aj.Spec.WorkloadType),
		ConfigHash:       ConfigHash(&aj.Spec),
		Image:            aj.Spec.Image,
		ImageDigest:      a.ImageID,
		Node:             a.Node,
		Result:           a.Result,
		Reason:           a.Reason,
		CheckpointPath:   checkpointPath,
		ResumedFromEpoch: a.ResumedFromEpoch,
		LastEpoch:        a.LastEpoch,
		Metrics:          map[string]float64{},
	}
	if e := aj.Spec.Experiment; e != nil {
		r.CommitSHA = e.CommitSHA
	}
	if a.StartTime != nil {
		t := a.StartTime.UTC()
		r.StartedAt = &t
	}
	if a.EndTime != nil {
		t := a.EndTime.UTC()
		r.EndedAt = &t
	}
	for k, v := range a.Metrics {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			r.Metrics[k] = f
		}
	}
	return r
}

// ConfigHash is the sha256 of everything that defines what the job
// computes: workload type, image, command, args, env, resources and the
// experiment's model, dataset and config. Two runs with the same hash ran
// the same configuration (on possibly different code; see CommitSHA).
func ConfigHash(s *v1alpha1.AIJobSpec) string {
	type cfg struct {
		WorkloadType string            `json:"workloadType"`
		Image        string            `json:"image"`
		Command      []string          `json:"command"`
		Args         []string          `json:"args"`
		Env          map[string]string `json:"env"`
		CPU          string            `json:"cpu"`
		Memory       string            `json:"memory"`
		Accelerator  string            `json:"accelerator"`
		Model        string            `json:"model"`
		Dataset      string            `json:"dataset"`
		Config       map[string]string `json:"config"`
	}
	cpu, mem := s.Resources.CPUQuantity(), s.Resources.MemoryQuantity()
	c := cfg{
		WorkloadType: string(s.WorkloadType), Image: s.Image, Command: s.Command, Args: s.Args,
		Env: map[string]string{}, CPU: cpu.String(), Memory: mem.String(),
	}
	for _, e := range s.Env {
		c.Env[e.Name] = e.Value // values from Secrets/ConfigMaps are references, not hashed
	}
	if a := s.Resources.Accelerator; a != nil {
		c.Accelerator = a.Kind + ":" + strconv.Itoa(int(a.Count))
	}
	if e := s.Experiment; e != nil {
		c.Model, c.Dataset, c.Config = e.Model, e.Dataset, e.Config
	}
	b, _ := json.Marshal(c) // map keys are sorted by encoding/json
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Memory is an in-memory Store, for tests and for running without
// PostgreSQL. Records are lost when the process exits.
type Memory struct {
	mu   sync.Mutex
	rows map[string]map[int32]AttemptRecord
	// Fail, if set, makes every call return this error (to test the
	// "store unavailable" path).
	Fail error
}

func NewMemory() *Memory { return &Memory{rows: map[string]map[int32]AttemptRecord{}} }

func (m *Memory) UpsertAttempt(_ context.Context, r AttemptRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	if m.rows[r.AIJobUID] == nil {
		m.rows[r.AIJobUID] = map[int32]AttemptRecord{}
	}
	m.rows[r.AIJobUID][r.Attempt] = r
	return nil
}

func (m *Memory) ListByJob(_ context.Context, uid string) ([]AttemptRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return nil, m.Fail
	}
	var out []AttemptRecord
	for _, r := range m.rows[uid] {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Attempt < out[j].Attempt })
	return out, nil
}
