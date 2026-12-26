package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

var errKilled = errors.New("killed")

// killStore stops working at its nth write: before it, after its commit, or
// it only asks the hub to stop, as a normal shutdown does.
type killStore struct {
	storage.Store
	mu     sync.Mutex
	n, at  int
	mode   string
	dead   bool
	stop   context.CancelFunc
	name   string
	onKill func()
}

func (k *killStore) write(name string, do func() error) error {
	k.mu.Lock()
	if k.dead {
		k.mu.Unlock()
		return errKilled
	}
	k.n++
	hit := k.n == k.at
	if hit {
		k.name = name
		k.dead = k.mode != "stop"
	}
	k.mu.Unlock()
	if !hit {
		return do()
	}
	if k.mode == "before" {
		k.stop()
		return errKilled
	}
	err := do()
	if k.onKill != nil {
		k.onKill()
	}
	k.stop()
	if k.mode == "after" {
		return errKilled
	}
	return err
}

func (k *killStore) Submit(ctx context.Context, rev string, r storage.Request) (t tasks.Task, err error) {
	err = k.write("Submit", func() error { t, err = k.Store.Submit(ctx, rev, r); return err })
	return t, err
}
func (k *killStore) Claim(ctx context.Context, not ...string) (t tasks.Task, err error) {
	// An empty claim writes nothing, so it does not count.
	k.mu.Lock()
	dead := k.dead
	k.mu.Unlock()
	if dead {
		return t, errKilled
	}
	t, err = k.Store.Claim(ctx, not...)
	if err != nil {
		return t, err
	}
	if e := k.write("Claim", func() error { return nil }); e != nil {
		return tasks.Task{}, e
	}
	return t, nil
}
func (k *killStore) RecordAgentEvents(ctx context.Context, id, a string, e []tasks.Event) error {
	return k.write("Record "+string(e[0].Kind), func() error { return k.Store.RecordAgentEvents(ctx, id, a, e) })
}
func (k *killStore) Advance(ctx context.Context, id, a string, c storage.StepCompletion, u ...storage.StepUsage) error {
	return k.write("Advance", func() error { return k.Store.Advance(ctx, id, a, c, u...) })
}
func (k *killStore) ParkSend(ctx context.Context, id, a string, s []string, u ...storage.StepUsage) error {
	return k.write("ParkSend", func() error { return k.Store.ParkSend(ctx, id, a, s, u...) })
}
func (k *killStore) WakeSend(ctx context.Context, id string) error {
	return k.write("WakeSend", func() error { return k.Store.WakeSend(ctx, id) })
}
func (k *killStore) Finish(ctx context.Context, id, a string, s tasks.Status, r string, d tasks.Delivery, u ...storage.StepUsage) error {
	return k.write("Finish", func() error { return k.Store.Finish(ctx, id, a, s, r, d, u...) })
}
func (k *killStore) Requeue(ctx context.Context, id, a string, u ...storage.StepUsage) error {
	return k.write("Requeue", func() error { return k.Store.Requeue(ctx, id, a, u...) })
}
func (k *killStore) Cancel(ctx context.Context, id string) error {
	return k.write("Cancel", func() error { return k.Store.Cancel(ctx, id) })
}

const nestedConfig = `{"apiVersion":"goworker/v1","max_slots":%d,"projects":{"repo":{"root":"/repo","max_parallel":%d}},
 "profiles":{"reader":{"adapter":"fake","access":"read_only"}},
 "workflows":{
  "parent":{"projects":["repo"],"steps":[%s,
   {"id":"send","type":"workflow","workflow":"middle","for_each":"split.tasks","with":{"summary":{"from":"item.text"}}}]},
  "middle":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":2000,"required":true}},"steps":[
   {"id":"one","type":"workflow","workflow":"child"},
   {"id":"after","type":"agent","profile":"reader","prompt":"Sum up."}]},
  "child":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":2000,"required":true}},
   "steps":[{"id":"read","type":"agent","profile":"reader","prompt":"Read the task."}]}}}`

func nestedAgents(string, agents.Options) (agents.Agent, error) {
	return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
		message := "Finished."
		if strings.Contains(step.Prompt, "Split the request.") {
			message = `{"tasks":[{"text":"first"},{"text":"second"},{"text":"first"}]}`
		}
		return fake.New(fake.Config{Message: message}).Run(ctx, step, sink)
	}), nil
}

func newNested(store storage.Store, dir string) *hub.Hub {
	h := hub.New(hub.Deps{Store: store, Workspace: hubtest.DeliveryWorkspace{}, StateDir: dir, Specs: hubtest.Adapters(), NewAgent: nestedAgents})
	h.MaintenanceEvery, h.RetryEvery = 10*time.Millisecond, 10*time.Millisecond
	return h
}

func runUntil(ctx context.Context, t *testing.T, h *hub.Hub) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("hub hung")
	}
}

func TestReviewKillAtEveryWrite(t *testing.T) {
	for _, parallel := range []int{1, 4} {
		for _, mode := range []string{"before", "after", "stop"} {
			for at := 1; at <= 75; at++ {
				t.Run(fmt.Sprintf("p%d/%s/%d", parallel, mode, at), func(t *testing.T) {
					t.Parallel()
					db, dir := hubtest.OpenStore(t), t.TempDir()
					first := newNested(db, dir)
					if _, err := first.Publish(t.Context(), fmt.Appendf(nil, nestedConfig, parallel, parallel, reviewSplit), "none", true); err != nil {
						t.Fatal(err)
					}
					parent, _, err := first.Submit(t.Context(), storage.Request{Workflow: "parent", Project: "repo"})
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					store := &killStore{Store: db, at: at, mode: mode, stop: cancel}
					go func() { // the task may end before the write
						for ctx.Err() == nil {
							if p, err := db.Get(ctx, parent.ID); err == nil && p.Status.Terminal() {
								time.Sleep(30 * time.Millisecond)
								cancel()
							}
							time.Sleep(5 * time.Millisecond)
						}
					}()
					runUntil(ctx, t, newNested(store, dir))

					ctx2, cancel2 := context.WithCancel(t.Context())
					defer cancel2()
					done := make(chan struct{})
					go func() { defer close(done); _ = newNested(db, dir).Run(ctx2) }()
					deadline := time.Now().Add(15 * time.Second)
					var p tasks.Task
					for {
						if p, err = db.Get(t.Context(), parent.ID); err != nil {
							t.Fatal(err)
						}
						if p.Status.Terminal() || time.Now().After(deadline) {
							break
						}
						time.Sleep(5 * time.Millisecond)
					}
					cancel2()
					<-done
					all, _ := db.List(t.Context())
					bad := p.Status != tasks.Succeeded || len(all) != 5
					var text strings.Builder
					for _, task := range all {
						events, _ := db.Events(t.Context(), task.ID)
						kinds := map[tasks.EventKind]int{}
						for _, e := range events {
							kinds[e.Kind]++
						}
						if kinds[tasks.TasksSent] > 1 || kinds[tasks.EventKind(tasks.Succeeded)] != 1 {
							bad = true
						}
						fmt.Fprintf(&text, "\n%s %s %s %s %q sent=%d done=%d", task.ID, task.ParentID, task.Workflow, task.Status, task.Reason, kinds[tasks.TasksSent], kinds[tasks.StepCompleted])
					}
					if bad {
						t.Errorf("killed %s write %d (%s):%s", mode, at, store.name, text.String())
					} else {
						t.Logf("ok %s %d %s", mode, at, store.name)
					}
				})
			}
		}
	}
}

func TestReviewStress(t *testing.T) {
	db, dir := hubtest.OpenStore(t), t.TempDir()
	h := newNested(db, dir)
	config := fmt.Appendf(nil, nestedConfig, 6, 6, reviewSplit)
	if _, err := h.Publish(t.Context(), config, "none", true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.Run(ctx) }()
	<-h.Ready()
	stopAt := time.Now().Add(12 * time.Second)
	var wg sync.WaitGroup
	loop := func(every time.Duration, do func(i int)) {
		wg.Go(func() {
			for i := 0; time.Now().Before(stopAt); i++ {
				do(i)
				time.Sleep(every)
			}
		})
	}
	loop(60*time.Millisecond, func(i int) {
		if _, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo", Key: fmt.Sprint("k", i)}); err != nil && !errors.Is(err, storage.ErrConflict) {
			t.Error(err)
		}
	})
	cancelled := map[string]bool{}
	loop(110*time.Millisecond, func(i int) {
		all, _ := db.List(ctx)
		for _, task := range all {
			if !task.Status.Terminal() && int(task.Seq)%4 == i%4 && (task.Workflow == "parent" || i%3 == 0) {
				if h.Cancel(ctx, task.ID) == nil {
					cancelled[task.ID] = true
				}
				return
			}
		}
	})
	loop(90*time.Millisecond, func(i int) {
		if i%2 == 0 {
			_ = h.PauseAutonomy(ctx, "x")
		} else {
			_ = h.ResumeAutonomy(ctx)
		}
	})
	loop(50*time.Millisecond, func(i int) {
		active, _ := db.Active(ctx)
		next := fmt.Appendf(nil, nestedConfig, 6-i%2, 6-i%2, reviewSplit)
		_, _ = h.Publish(ctx, next, active.ID, true)
	})
	loop(40*time.Millisecond, func(int) { _ = h.SetStartApproval(ctx, false) })
	wg.Wait()
	_ = h.ResumeAutonomy(ctx)
	deadline := time.Now().Add(25 * time.Second)
	for {
		open := 0
		all, _ := db.List(ctx)
		for _, task := range all {
			if !task.Status.Terminal() {
				open++
			}
		}
		if open == 0 {
			t.Logf("%d tasks, %d parents cancelled", len(all), len(cancelled))
			break
		}
		if time.Now().After(deadline) {
			for _, task := range all {
				if !task.Status.Terminal() {
					t.Errorf("stuck %s %s %s %q", task.ID, task.Workflow, task.Status, task.Reason)
				}
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	byID := map[string]tasks.Task{}
	all, _ := db.List(ctx)
	for _, task := range all {
		byID[task.ID] = task
	}
	for _, task := range all {
		if p, ok := byID[task.ParentID]; ok && p.Status == tasks.Cancelled && task.Status != tasks.Cancelled && task.Status != tasks.Succeeded {
			t.Errorf("parent %s cancelled, child %s %s %q", p.ID, task.ID, task.Status, task.Reason)
		}
		if task.Status == tasks.Failed || task.Status == tasks.Interrupted {
			t.Logf("%s %s parent=%s %s %q", task.ID, task.Workflow, task.ParentID, task.Status, task.Reason)
		}
	}
	cancel()
	<-done
}

// The answer of a full batch must fit in the evidence of the step.
func TestReviewAnswerOfFullBatchFits(t *testing.T) {
	for _, tt := range []struct{ name, title string }{
		{"plain", strings.Repeat("a", 116)},
		{"markup", strings.Repeat("<b>&", 29)},
		{"half", strings.Repeat("<p>texto</p>", 9)},
		{"emoji", strings.Repeat("🚀", 116)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := hubtest.OpenStore(t)
			var items []map[string]string
			for i := range 50 {
				items = append(items, map[string]string{"text": fmt.Sprintf("%02d %s", i, tt.title)})
			}
			list, _ := json.Marshal(map[string]any{"tasks": items})
			config := strings.Replace(batchConfig("", "", ""), `"apiVersion":"goworker/v1",`, `"apiVersion":"goworker/v1","max_slots":8,`, 1)
			config = strings.Replace(config, `"root":"/repo"`, `"root":"/repo","max_parallel":8`, 1)
			config = strings.Replace(config, `"output":{`, `"output":{"max_bytes":65536,`, 1)
			h := reviewHub(t, db, config, string(list))
			parent, _, err := h.Submit(t.Context(), storage.Request{Workflow: "parent", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			hubtest.StartHub(t, h)
			ended := waitEnd(t, db, parent.ID)
			children, _ := db.Children(t.Context(), parent.ID)
			ok := 0
			for _, id := range children {
				if c, _ := db.Get(t.Context(), id); c.Status == tasks.Succeeded {
					ok++
				}
			}
			t.Logf("%d of %d children succeeded, parent %s %q", ok, len(children), ended.Status, ended.Reason)
			if ended.Status != tasks.Succeeded {
				t.Error("the parent failed")
			}
		})
	}
}

// An approval can name a send step.
func TestReviewApprovalOfSend(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	config := strings.Replace(batchConfig("", "", ""), `"with":{"summary":{"from":"item.text"}}}`, `"with":{"summary":{"from":"item.text"}}},{"id":"ok","type":"approval","of":["send"]}`, 1)
	h := reviewHub(t, db, config, threeTasks)
	parent, _, err := h.Submit(t.Context(), storage.Request{Workflow: "parent", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, parent.ID, tasks.AwaitingApproval)
	ap := hubtest.SoleApproval(t, db)
	if _, err := h.Decide(t.Context(), ap.ID, ap.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	p := waitEnd(t, db, parent.ID)
	t.Logf("%s %q", p.Status, p.Reason)
}
