package a2a

import (
	"strconv"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"kagent-collab/proxy/internal/liveview"
)

// The forwarder keeps the newest MaxMessages records and drops the oldest.
func TestRecordsKeepNewest(t *testing.T) {
	r := NewRecords()
	for i := range MaxMessages + 5 {
		r.putMessage(MessageRecord{ID: strconv.Itoa(i)})
	}
	if _, ok := r.Message("4"); ok {
		t.Fatal("record 4 should have been dropped")
	}
	if _, ok := r.Message("5"); !ok {
		t.Fatal("record 5 should be kept")
	}
	if _, ok := r.Message(strconv.Itoa(MaxMessages + 4)); !ok {
		t.Fatal("newest record missing")
	}
}

func TestSessionStateAfter(t *testing.T) {
	for state, want := range map[a2a.TaskState]string{
		a2a.TaskStateCompleted:     liveview.StateIdle,
		a2a.TaskStateInputRequired: liveview.StateIdle,
		a2a.TaskStateAuthRequired:  liveview.StateIdle,
		a2a.TaskStateFailed:        liveview.StateFailed,
		a2a.TaskStateCanceled:      liveview.StateFailed,
		a2a.TaskStateRejected:      liveview.StateFailed,
	} {
		if got := sessionStateAfter(state); got != want {
			t.Errorf("%s: %s, want %s", state, got, want)
		}
	}
}
