package models

// Compute values for BenchmarkScope.Compute and job_tasks.compute. They match
// the CHECK constraints added by migration 20261117120200.
const (
	ComputeGPU = "gpu"
	ComputeCPU = "cpu"
)

// BenchmarkScope is the engine half of every benchmark bookkeeping key:
// agent_benchmarks, benchmark_requests, agent_benchmark_blocklist and
// agent_benchmark_history are keyed on (agent, attack_mode, hash_type, ...)
// PLUS this scope, so a John speed and a hashcat speed for the same agent,
// hash type and attack mode never overwrite or satisfy each other.
//
// Every read, write, request, blocklist check, cooldown check and failure
// attribution passes one of these. The zero value normalizes to
// HashcatScope(), which is what every row written before the John engine
// existed is.
type BenchmarkScope struct {
	Engine  BinaryType `json:"engine" db:"engine"`
	Compute string     `json:"compute" db:"compute"`
}

// HashcatScope is the scope of every hashcat benchmark: hashcat on GPU.
func HashcatScope() BenchmarkScope {
	return BenchmarkScope{Engine: BinaryTypeHashcat, Compute: ComputeGPU}
}

// Normalize maps an empty engine to hashcat and an empty compute to gpu, the
// column defaults. Other values are returned unchanged.
func (s BenchmarkScope) Normalize() BenchmarkScope {
	return BenchmarkScope{
		Engine:  NormalizeEngine(s.Engine),
		Compute: normalizeCompute(s.Compute),
	}
}

// IsHashcat reports whether the normalized scope is the hashcat GPU scope.
func (s BenchmarkScope) IsHashcat() bool {
	return s.Normalize() == HashcatScope()
}

func normalizeCompute(c string) string {
	if c == "" {
		return ComputeGPU
	}
	return c
}
