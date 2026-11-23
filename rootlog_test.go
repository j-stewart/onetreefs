package onetreefs

import "testing"

type BadRootLogEntry struct {
	payload uint64
}

func (e *BadRootLogEntry) Replay(rl *RootLog) {
}

func (e *BadRootLogEntry) Serialize(b DataWriter) {
	b.Write64(999999) // a never-used rootlog entry value
	b.Write64(e.payload)
}

func TestReplayRootLogBadEntry(t *testing.T) {
	snap := createForTest(testSuperblock)
	snap.sr.log.WriteUpdate([]RootLogEntry{&BadRootLogEntry{6}})
	_, err := ReadSuperRoot(snap.sr.dev)
	if err == nil {
		t.Fatalf("expected failure reading rootlog")
	}
}
