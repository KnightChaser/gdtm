package transfer

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidTransitions(t *testing.T) {
	valid := [][2]State{
		{StateQueued, StatePreparing},
		{StatePreparing, StateTransferring},
		{StateTransferring, StateRetryWaiting},
		{StateRetryWaiting, StateTransferring},
		{StateTransferring, StateVerifying},
		{StateVerifying, StateCompleted},
		{StateTransferring, StatePausing},
		{StatePausing, StatePaused},
		{StatePaused, StateQueued},
		{StatePaused, StatePreparing},
		{StateTransferring, StateFailedRecoverable},
		{StateFailedRecoverable, StateQueued},
		{StateFailedRecoverable, StatePreparing},
		{StateTransferring, StateActionRequired},
		{StateActionRequired, StateQueued},
		{StateActionRequired, StatePreparing},
		{StateQueued, StateCancelling},
		{StateCancelling, StateCancelled},
	}

	for _, pair := range valid {
		if err := ValidateTransition(pair[0], pair[1]); err != nil {
			t.Errorf("expected %s -> %s to be valid, got %v", pair[0], pair[1], err)
		}
	}
}

func TestInvalidTransitions(t *testing.T) {
	invalid := [][2]State{
		{StateQueued, StateCompleted},
		{StateQueued, StateTransferring},
		{StateCompleted, StatePreparing},
		{StateCompleted, StateCancelled},
		{StateCancelled, StateQueued},
		{StatePaused, StateTransferring},
		{StatePreparing, StateCompleted},
	}

	for _, pair := range invalid {
		err := ValidateTransition(pair[0], pair[1])
		if !errors.Is(err, ErrInvalidTransition) {
			t.Errorf("expected %s -> %s to fail with ErrInvalidTransition, got %v", pair[0], pair[1], err)
		}
	}
}

func TestJobRedactsSessionURI(t *testing.T) {
	secret := "https://www.googleapis.com/upload/drive/v3/files?upload_id=top-secret"
	job := Job{
		ID:                  "job-1",
		Direction:           DirectionUpload,
		State:               StateTransferring,
		TotalBytes:          322122547200,
		ChunkSize:           67108864,
		ConfirmedOffset:     220331822284,
		EncryptedSessionURI: []byte(secret),
	}

	if strings.Contains(job.String(), secret) {
		t.Fatal("Job.String() must not contain session URI")
	}

	data, err := json.Marshal(job)
	if err != nil {
		t.Fatalf("json.Marshal(job) error = %v", err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatal("JSON serialization of Job must not contain EncryptedSessionURI")
	}
}
