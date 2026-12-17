package transfer

import "testing"

func TestTransferConstants(t *testing.T) {
	if DirectionUpload == DirectionDownload {
		t.Fatal("upload and download directions must differ")
	}
	if StateQueued == StateCompleted {
		t.Fatal("queued and completed states must differ")
	}
}
