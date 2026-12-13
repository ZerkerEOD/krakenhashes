package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
)

// John compute preferences accepted in EngineOptions.JohnCompute. An empty
// value means JohnComputeAuto.
const (
	JohnComputeAuto   = "auto"
	JohnComputeCPU    = "cpu"
	JohnComputeOpenCL = "opencl"
)

// NormalizeEngine returns BinaryTypeHashcat for an empty engine and the value
// unchanged otherwise. A request or struct that never set the engine means
// hashcat, which is also the column default.
func NormalizeEngine(e BinaryType) BinaryType {
	if e == "" {
		return BinaryTypeHashcat
	}
	return e
}

// EngineOptions holds engine-specific job settings, stored as JSONB in the
// engine_options column of preset_jobs and job_executions. It is always empty
// for hashcat jobs.
type EngineOptions struct {
	// JohnCompute is the John compute preference: auto, cpu or opencl. Empty
	// means auto.
	JohnCompute string `json:"john_compute,omitempty"`
	// Note: the John incremental attack is deferred, so no incremental-mode
	// option is carried here yet.
}

// IsEmpty reports whether no option is set.
func (o EngineOptions) IsEmpty() bool {
	return o == EngineOptions{}
}

// Value implements the driver.Valuer interface for JSONB serialization. An
// empty value is written as {} because the column is NOT NULL.
func (o EngineOptions) Value() (driver.Value, error) {
	return json.Marshal(o)
}

// Scan implements the sql.Scanner interface for JSONB deserialization. NULL and
// empty input scan as empty options.
func (o *EngineOptions) Scan(value interface{}) error {
	*o = EngineOptions{}
	if value == nil {
		return nil
	}

	var bytes []byte
	switch v := value.(type) {
	case string:
		bytes = []byte(v)
	case []byte:
		bytes = v
	default:
		return fmt.Errorf("unsupported type for EngineOptions: %T", value)
	}
	if len(bytes) == 0 {
		return nil
	}

	return json.Unmarshal(bytes, o)
}
