package pipeline

import (
	"context"
	"testing"
	"time"
)

func TestWorkflowWaitCancellation(t *testing.T) {
	registry := NewWorkflowRegistry()
	rec := &workflowRunRecord{run: WorkflowRun{WorkflowID: "test", Status: "running"}, done: make(chan struct{})}
	registry.runs["test"] = rec
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Now()
	got, ok := registry.WaitForContext(ctx, "test", 5*time.Second)
	if !ok || time.Since(start) > time.Second || got.Status != "running" || got.WorkflowID != "test" {
		t.Fatalf("cancelled wait did not return the running snapshot: %+v", got)
	}
	rec.run.Status = "ok"
	close(rec.done)
	if final, ok := registry.WaitFor("test", time.Second); !ok || final.Status != "ok" {
		t.Fatal("run unavailable after cancellation")
	}
}
