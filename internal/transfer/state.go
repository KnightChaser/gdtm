package transfer

import (
	"errors"
	"fmt"
)

// ErrInvalidTransition is returned when a job state transition violates §5.1.
var ErrInvalidTransition = errors.New("invalid job state transition")

var allowedTransitions = map[State]map[State]bool{
	StateQueued: {
		StatePausing:           true,
		StateFailedRecoverable: true,
		StateActionRequired:    true,
		StatePreparing:         true,
		StateCancelling:        true,
	},
	StatePreparing: {
		StateRetryWaiting:      true,
		StateTransferring:      true,
		StateVerifying:         true, // e.g., zero-byte or resumed already-complete file
		StatePausing:           true,
		StateFailedRecoverable: true,
		StateActionRequired:    true,
		StateCancelling:        true,
	},
	StateTransferring: {
		StateVerifying:         true,
		StateRetryWaiting:      true,
		StatePausing:           true,
		StateFailedRecoverable: true,
		StateActionRequired:    true,
		StateCancelling:        true,
	},
	StateRetryWaiting: {
		StateVerifying:         true,
		StateTransferring:      true,
		StatePreparing:         true,
		StatePausing:           true,
		StateFailedRecoverable: true,
		StateActionRequired:    true,
		StateCancelling:        true,
	},
	StateVerifying: {
		StateRetryWaiting:      true,
		StateCompleted:         true,
		StatePausing:           true,
		StateFailedRecoverable: true,
		StateActionRequired:    true,
		StateCancelling:        true,
	},
	StatePausing: {
		StatePaused:            true,
		StateFailedRecoverable: true,
		StateActionRequired:    true,
		StateCancelling:        true,
	},
	StatePaused: {
		StateQueued:     true,
		StatePreparing:  true,
		StateCancelling: true,
	},
	StateFailedRecoverable: {
		StateQueued:     true,
		StatePreparing:  true,
		StateCancelling: true,
	},
	StateActionRequired: {
		StateQueued:     true,
		StatePreparing:  true,
		StateCancelling: true,
	},
	StateCancelling: {
		StateCancelled: true,
	},
	StateCompleted: {},
	StateCancelled: {},
}

// CanTransition reports whether transitioning from `from` to `to` is valid per §5.1.
func CanTransition(from, to State) bool {
	next, ok := allowedTransitions[from]
	if !ok {
		return false
	}
	return next[to]
}

// ValidateTransition returns nil if `from -> to` is valid, or ErrInvalidTransition otherwise.
func ValidateTransition(from, to State) error {
	if !CanTransition(from, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
	}
	return nil
}

// IsTerminal reports whether the state is terminal (Completed or Cancelled).
func IsTerminal(s State) bool {
	return s == StateCompleted || s == StateCancelled
}

// IsActive reports whether the state represents an in-flight worker state that must be reconciled on restart.
func IsActive(s State) bool {
	switch s {
	case StatePreparing, StateTransferring, StateRetryWaiting, StateVerifying, StatePausing, StateCancelling:
		return true
	default:
		return false
	}
}
