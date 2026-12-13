package services

import (
	"context"
	"fmt"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// JohnAvailabilityFunc reports whether the John the Ripper engine is currently
// selectable. John has no compile-time or settings kill-switch: it is available
// exactly when an admin has registered at least one ACTIVE, VERIFIED John
// binary. A false result means John job creation is rejected and GET
// /api/engines reports john disabled; a non-nil error is a store lookup failure
// that the caller surfaces as an internal error, never as invalid input.
type JohnAvailabilityFunc func(ctx context.Context) (bool, error)

// NewJohnAvailabilityCheck returns a JohnAvailabilityFunc backed by the binary
// store: John is available iff there is at least one active, verified John
// binary (binary.Manager.CountActiveBinaries counts only is_active + verified
// rows). This is the single source of truth shared by ValidateJobEngine and the
// GET /api/engines handler, so the UI and job acceptance always agree. A nil
// manager is treated as "John unavailable" (fail closed).
func NewJohnAvailabilityCheck(mgr binary.Manager) JohnAvailabilityFunc {
	return func(ctx context.Context) (bool, error) {
		if mgr == nil {
			return false, nil
		}
		count, err := mgr.CountActiveBinaries(ctx, binary.BinaryTypeJohn)
		if err != nil {
			return false, err
		}
		return count > 0, nil
	}
}

// ValidateJobEngine is the single engine check shared by preset create/update,
// job-from-preset/workflow and custom job creation.
//
// engine may be empty, which means hashcat. hashType is the hash type the job
// will crack; pass nil where it is not known (a preset template carries no hash
// type), in which case only the hash-type-independent checks run.
//
// The John engine has no on/off toggle: it is available exactly when an active,
// verified John binary is registered. johnAvailable reports that (build one with
// NewJohnAvailabilityCheck) and is consulted only on the John path, so the
// hashcat path never touches the binary store and its behavior is unchanged. A
// nil johnAvailable is treated as "John unavailable" (fail closed).
//
// Errors wrap models.ErrInvalidInput so handlers can answer 400, except a
// johnAvailable lookup failure, which is returned as an internal error.
func ValidateJobEngine(ctx context.Context, engine models.BinaryType, opts models.EngineOptions, hashType *models.HashType, johnAvailable JohnAvailabilityFunc) error {
	switch models.NormalizeEngine(engine) {
	case models.BinaryTypeHashcat:
		if !opts.IsEmpty() {
			return fmt.Errorf("%w: engine_options must be empty for the hashcat engine", models.ErrInvalidInput)
		}
		if hashType != nil && !hashType.HashcatSupported {
			return fmt.Errorf("%w: hash type %d (%s) is not supported by hashcat", models.ErrInvalidInput, hashType.ID, hashType.Name)
		}
		return nil

	case models.BinaryTypeJohn:
		switch opts.JohnCompute {
		case "", models.JohnComputeAuto, models.JohnComputeCPU, models.JohnComputeOpenCL:
		default:
			return fmt.Errorf("%w: invalid john_compute %q (allowed: auto, cpu, opencl)", models.ErrInvalidInput, opts.JohnCompute)
		}
		available := false
		if johnAvailable != nil {
			var err error
			available, err = johnAvailable(ctx)
			if err != nil {
				return fmt.Errorf("failed to check John engine availability: %w", err)
			}
		}
		if !available {
			return fmt.Errorf("%w: the John engine is unavailable: no John binary has been registered", models.ErrInvalidInput)
		}
		if hashType != nil && !hashType.HasJohnFormat() {
			return fmt.Errorf("%w: hash type %d (%s) has no John format", models.ErrInvalidInput, hashType.ID, hashType.Name)
		}
		return nil

	default:
		return fmt.Errorf("%w: invalid engine %q (allowed: hashcat, john)", models.ErrInvalidInput, engine)
	}
}

// ValidateEngineAttackMode rejects a John job whose attack mode the John
// executor cannot run. The Phase-3 John executor runs only wordlist (attack
// mode 0) and mask (attack mode 3) attacks; combinator (1), hybrid (6, 7) and
// association (9) are hashcat-only and have no John equivalent in this engine.
//
// hashcat accepts every attack mode, exactly as before: the check is a no-op
// for the hashcat engine (and for an empty engine, which normalizes to
// hashcat), so hashcat job creation is byte-identical in behavior.
//
// This is a separate check from ValidateJobEngine so the existing engine
// validation keeps its signature; the two run together at each job-creation
// site. Errors wrap models.ErrInvalidInput so handlers can answer 400.
func ValidateEngineAttackMode(engine models.BinaryType, attackMode models.AttackMode) error {
	if models.NormalizeEngine(engine) != models.BinaryTypeJohn {
		return nil
	}
	switch attackMode {
	case models.AttackModeStraight, models.AttackModeBruteForce:
		return nil
	default:
		return fmt.Errorf("%w: the John engine supports only wordlist (attack mode 0) and mask (attack mode 3) attacks, not attack mode %d", models.ErrInvalidInput, int(attackMode))
	}
}

// ValidateEngineIncrement rejects a John job that requests mask increment. The
// increment_mode values are off|increment|increment_inverse (migration 000086);
// John mask increment is not supported this release, so John accepts only "" and
// "off".
//
// Like ValidateEngineAttackMode this is a no-op for the hashcat engine (and for an
// empty engine, which normalizes to hashcat), so hashcat job creation is unchanged:
// every increment mode stays valid there. It runs right after ValidateEngineAttackMode
// at each job-creation site. Errors wrap models.ErrInvalidInput so handlers answer 400.
func ValidateEngineIncrement(engine models.BinaryType, incrementMode string) error {
	if models.NormalizeEngine(engine) != models.BinaryTypeJohn {
		return nil
	}
	switch incrementMode {
	case "", "off":
		return nil
	default:
		return fmt.Errorf("%w: the John engine does not support mask increment this release (increment_mode=%q)", models.ErrInvalidInput, incrementMode)
	}
}
