package a2a

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
)

func userAuth(user string) taskstore.Authenticator {
	return func(context.Context) (string, error) { return user, nil }
}

func taskFor(id, contextID string, state a2a.TaskState) *a2a.Task {
	return &a2a.Task{
		ID:        a2a.TaskID(id),
		ContextID: contextID,
		Status:    a2a.TaskStatus{State: state},
		History: []*a2a.Message{{
			ID:        "m-" + id,
			Role:      a2a.MessageRoleUser,
			Parts:     a2a.ContentParts{a2a.NewTextPart("hello")},
			TaskID:    a2a.TaskID(id),
			ContextID: contextID,
		}},
	}
}

// TestTaskStoreContract runs the same contract against the durable file store
// and the SDK InMemory store. InMemory is only a test double here; production
// uses FileTaskStore on the control plane.
func TestTaskStoreContract(t *testing.T) {
	stores := map[string]func(t *testing.T) TaskStore{
		"file": func(t *testing.T) TaskStore {
			s, err := NewFileTaskStore(t.TempDir(), userAuth("u1"))
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		"inmemory-testdouble": func(t *testing.T) TaskStore {
			return taskstore.NewInMemory(&taskstore.InMemoryStoreConfig{Authenticator: userAuth("u1")})
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := open(t)
			task := taskFor("t1", "c1", a2a.TaskStateSubmitted)

			v1, err := store.Create(ctx, task)
			if err != nil {
				t.Fatal(err)
			}
			if v1 != 1 {
				t.Fatalf("create version %d", v1)
			}
			if _, err := store.Create(ctx, task); !errors.Is(err, taskstore.ErrTaskAlreadyExists) {
				t.Fatalf("duplicate create: %v", err)
			}
			got, err := store.Get(ctx, "t1")
			if err != nil {
				t.Fatal(err)
			}
			if got.Task.ID != "t1" || got.Version != v1 {
				t.Fatalf("get %+v", got)
			}

			updated := *got.Task
			updated.Status = a2a.TaskStatus{State: a2a.TaskStateWorking}
			v2, err := store.Update(ctx, &taskstore.UpdateRequest{Task: &updated, PrevVersion: v1})
			if err != nil {
				t.Fatal(err)
			}
			if v2 != v1+1 {
				t.Fatalf("update version %d", v2)
			}
			if _, err := store.Update(ctx, &taskstore.UpdateRequest{Task: &updated, PrevVersion: v1}); !errors.Is(err, taskstore.ErrConcurrentModification) {
				t.Fatalf("stale update: %v", err)
			}
			got, err = store.Get(ctx, "t1")
			if err != nil {
				t.Fatal(err)
			}
			if got.Task.Status.State != a2a.TaskStateWorking {
				t.Fatalf("state %s", got.Task.Status.State)
			}
			if _, err := store.Get(ctx, "missing"); !errors.Is(err, a2a.ErrTaskNotFound) {
				t.Fatalf("missing get: %v", err)
			}
			if _, err := store.Update(ctx, &taskstore.UpdateRequest{Task: taskFor("missing", "c1", a2a.TaskStateWorking)}); !errors.Is(err, a2a.ErrTaskNotFound) {
				t.Fatalf("missing update: %v", err)
			}

			list, err := store.List(ctx, &a2a.ListTasksRequest{ContextID: "c1"})
			if err != nil {
				t.Fatal(err)
			}
			if list.TotalSize != 1 || len(list.Tasks) != 1 || list.Tasks[0].ID != "t1" {
				t.Fatalf("list %+v", list)
			}
		})
	}
}

func TestFileTaskStorePersistenceAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s1, err := NewFileTaskStore(dir, userAuth("u1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Create(ctx, taskFor("persist-1", "ctx", a2a.TaskStateSubmitted)); err != nil {
		t.Fatal(err)
	}

	s2, err := NewFileTaskStore(dir, userAuth("u1"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s2.Get(ctx, "persist-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Task.ContextID != "ctx" {
		t.Fatalf("context %q", got.Task.ContextID)
	}
	updated := *got.Task
	updated.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
	if _, err := s2.Update(ctx, &taskstore.UpdateRequest{Task: &updated, PrevVersion: got.Version}); err != nil {
		t.Fatal(err)
	}

	s3, err := NewFileTaskStore(dir, userAuth("u1"))
	if err != nil {
		t.Fatal(err)
	}
	got, err = s3.Get(ctx, "persist-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Task.Status.State != a2a.TaskStateCompleted || got.Version != 2 {
		t.Fatalf("after reopen: %+v", got)
	}
}

func TestFileTaskStorePagination(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileTaskStore(t.TempDir(), userAuth("u1"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Unix(1_700_000_000, 0)
	for i, id := range []string{"t1", "t2", "t3"} {
		store.now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
		if _, err := store.Create(ctx, taskFor(id, "c", a2a.TaskStateSubmitted)); err != nil {
			t.Fatal(err)
		}
	}
	store.now = time.Now
	page1, err := store.List(ctx, &a2a.ListTasksRequest{PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if page1.TotalSize != 3 || len(page1.Tasks) != 2 || page1.Tasks[0].ID != "t3" || page1.Tasks[1].ID != "t2" {
		t.Fatalf("page1 %+v", page1)
	}
	if page1.NextPageToken == "" {
		t.Fatal("missing next page token")
	}
	page2, err := store.List(ctx, &a2a.ListTasksRequest{PageSize: 2, PageToken: page1.NextPageToken})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Tasks) != 1 || page2.Tasks[0].ID != "t1" || page2.NextPageToken != "" {
		t.Fatalf("page2 %+v", page2)
	}
	if _, err := store.List(ctx, &a2a.ListTasksRequest{PageSize: 101}); !errors.Is(err, a2a.ErrInvalidRequest) {
		t.Fatalf("bad page size: %v", err)
	}
}

func TestFileTaskStoreUserIsolation(t *testing.T) {
	type ctxKey struct{}
	auth := func(ctx context.Context) (string, error) {
		user, _ := ctx.Value(ctxKey{}).(string)
		return user, nil
	}
	store, err := NewFileTaskStore(t.TempDir(), auth)
	if err != nil {
		t.Fatal(err)
	}
	alice := context.WithValue(context.Background(), ctxKey{}, "alice")
	bob := context.WithValue(context.Background(), ctxKey{}, "bob")
	if _, err := store.Create(alice, taskFor("secret", "c", a2a.TaskStateSubmitted)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(bob, "secret"); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("cross-user get: %v", err)
	}
	list, err := store.List(bob, &a2a.ListTasksRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if list.TotalSize != 0 {
		t.Fatalf("bob sees %d tasks", list.TotalSize)
	}
	if _, err := store.Get(context.Background(), "secret"); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("anonymous get: %v", err)
	}
}

func TestFileTaskStoreRejectsInvalidTasks(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileTaskStore(t.TempDir(), userAuth("u1"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []*a2a.Task{
		nil,
		{ContextID: "c"},
		{ID: "t"},
	}
	for _, task := range cases {
		if _, err := store.Create(ctx, task); !errors.Is(err, a2a.ErrInvalidRequest) {
			t.Fatalf("invalid task accepted: %+v err=%v", task, err)
		}
	}
}

func TestFileTaskStoreListWithoutUser(t *testing.T) {
	store, err := NewFileTaskStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(context.Background(), &a2a.ListTasksRequest{}); !errors.Is(err, a2a.ErrUnauthenticated) {
		t.Fatalf("empty user list: %v", err)
	}
}
