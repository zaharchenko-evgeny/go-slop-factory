package statekit

import (
	"testing"
)

func TestLeaseLifecycleAndReopen(t *testing.T) {
	sd := NewStateDirAt(t.TempDir(), "demo")

	if sd.IsTaskLeased("local", "T-1") {
		t.Fatal("expected T-1 not leased initially")
	}

	l1, err := sd.AcquireLease(Lease{
		Environment: "main",
		Tracker:     "local",
		TaskID:      "T-1",
		RootDir:     "/tmp/wt/demo/local-t-1",
		WorkDir:     "/tmp/wt/demo/local-t-1/app",
		Branch:      "ez/T-1-fix",
	})
	if err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	if l1.LeaseID == "" || !sd.IsTaskLeased("local", "T-1") {
		t.Fatalf("expected active lease, got %+v", l1)
	}

	// Idempotent re-acquire keeps the same lease id.
	l1Again, err := sd.AcquireLease(Lease{
		Environment: "main",
		Tracker:     "local",
		TaskID:      "T-1",
		RootDir:     "/tmp/wt/demo/local-t-1",
		WorkDir:     "/tmp/wt/demo/local-t-1/app",
		Branch:      "ez/T-1-fix",
	})
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	if l1Again.LeaseID != l1.LeaseID {
		t.Fatalf("idempotent re-acquire changed lease id: %s vs %s", l1.LeaseID, l1Again.LeaseID)
	}

	roots := sd.LeasedWorktreeRoots()
	if !roots["/tmp/wt/demo/local-t-1"] {
		t.Fatalf("expected root in LeasedWorktreeRoots, got %+v", roots)
	}

	released, err := sd.ReleaseLease("local", "T-1")
	if err != nil || !released {
		t.Fatalf("ReleaseLease: released=%t err=%v", released, err)
	}
	if sd.IsTaskLeased("local", "T-1") {
		t.Fatal("expected T-1 unleased after release")
	}
	releasedAgain, err := sd.ReleaseLease("local", "T-1")
	if err != nil || releasedAgain {
		t.Fatalf("second ReleaseLease should return false, nil; got %t, %v", releasedAgain, err)
	}

	// Reopen after release succeeds with a fresh lease id.
	l2, err := sd.AcquireLease(Lease{
		Environment: "main",
		Tracker:     "local",
		TaskID:      "T-1",
		RootDir:     "/tmp/wt/demo/local-t-1",
		WorkDir:     "/tmp/wt/demo/local-t-1/app",
	})
	if err != nil {
		t.Fatalf("reopen AcquireLease: %v", err)
	}
	if l2.LeaseID == "" || l2.LeaseID == l1.LeaseID {
		t.Fatalf("expected new lease id on reopen, got %q (old %q)", l2.LeaseID, l1.LeaseID)
	}
}
