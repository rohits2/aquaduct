// Tests for the resource reconciliation helper.
package resource

import "testing"

func TestResource_Create(t *testing.T) {
	t.Log("TestResource_Create")
	created := false
	opts := Options{
		Name: "create-test",
		Log:  t.Log,
		Exists: func() bool {
			return false
		},
		ShouldExist: func() bool {
			return true
		},
		IsUpToDate: func() bool { return false },
		Create: func() error {
			created = true
			return nil
		},
		Update: func() error { t.Fatal("update should not be called"); return nil },
		Delete: func() error { t.Fatal("delete should not be called"); return nil },
	}

	changed, err := Resource(opts)
	if err != nil {
		t.Fatalf("expected err=nil, got %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true when creating")
	}
	if !created {
		t.Fatalf("create callback was not invoked")
	}
}

func TestResource_Update(t *testing.T) {
	t.Log("TestResource_Update")
	updated := false
	opts := Options{
		Name: "update-test",
		Log:  t.Log,
		Exists: func() bool {
			return true
		},
		ShouldExist: func() bool {
			return true
		},
		IsUpToDate: func() bool { return false },
		Create:     func() error { t.Fatal("create should not be called"); return nil },
		Update: func() error {
			updated = true
			return nil
		},
		Delete: func() error { t.Fatal("delete should not be called"); return nil },
	}

	changed, err := Resource(opts)
	if err != nil {
		t.Fatalf("expected err=nil, got %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true when updating")
	}
	if !updated {
		t.Fatalf("update callback was not invoked")
	}
}

func TestResource_Delete(t *testing.T) {
	t.Log("TestResource_Delete")
	deleted := false
	opts := Options{
		Name: "delete-test",
		Log:  t.Log,
		Exists: func() bool {
			return true
		},
		ShouldExist: func() bool {
			return false
		},
		IsUpToDate: func() bool { return true },
		Create:     func() error { t.Fatal("create should not be called"); return nil },
		Update:     func() error { t.Fatal("update should not be called"); return nil },
		Delete: func() error {
			deleted = true
			return nil
		},
	}

	changed, err := Resource(opts)
	if err != nil {
		t.Fatalf("expected err=nil, got %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true when deleting")
	}
	if !deleted {
		t.Fatalf("delete callback was not invoked")
	}
}

func TestResource_NoOp(t *testing.T) {
	t.Log("TestResource_NoOp")
	opts := Options{
		Name: "noop-test",
		Log:  t.Log,
		Exists: func() bool {
			return false
		},
		ShouldExist: func() bool {
			return false
		},
		IsUpToDate: func() bool { return true },
		Create:     func() error { t.Fatal("create should not be called"); return nil },
		Update:     func() error { t.Fatal("update should not be called"); return nil },
		Delete:     func() error { t.Fatal("delete should not be called"); return nil },
	}

	changed, err := Resource(opts)
	if err != nil {
		t.Fatalf("expected err=nil for no-op, got %v", err)
	}
	if changed {
		t.Fatalf("expected changed=false for no-op")
	}
}
