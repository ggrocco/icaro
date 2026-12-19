package service

import (
	"context"
	"testing"

	"icaro/internal/store"
)

func TestGetRunShowsChecks(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	y := `version: 1
name: nightly
triggers: [{type: manual}]
steps:
  - id: build
    image: busybox
`
	if _, err := svc.ApplyWorkflow(ctx, y, "t"); err != nil {
		t.Fatal(err)
	}
	run, err := svc.StartRun(ctx, "nightly", nil, "ana")
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetRun(ctx, run.ID)
	if err != nil || got.Checks != nil {
		t.Fatalf("%+v %v", got.Checks, err)
	}
	if _, err := svc.store.EnsureRunChecks(ctx, run.ID, []*store.RunCheck{
		{RunID: run.ID, Integration: "github", Reporter: "statuses", Name: "icaro / nightly"},
		{RunID: run.ID, StepID: "build", Integration: "github", Reporter: "statuses", Name: "icaro / nightly / build", OffReason: "target sha renders empty"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.CheckFailed(ctx, run.ID, 0, "", "HTTP 502"); err != nil {
		t.Fatal(err)
	}
	got, err = svc.GetRun(ctx, run.ID)
	if err != nil || len(got.Checks) != 2 {
		t.Fatalf("%+v %v", got.Checks, err)
	}
	byStep := map[string]CheckInfo{}
	for _, c := range got.Checks {
		byStep[c.Step] = c
	}
	r := byStep[""]
	if r.Name != "icaro / nightly" || r.Error != "HTTP 502" || r.Attempts != 1 || r.FailingSince == nil || r.UpdatedAt == "" || r.Integration != "github" || r.Reporter != "statuses" {
		t.Fatalf("%+v", r)
	}
	if s := byStep["build"]; s.Off != "target sha renders empty" || s.FailingSince != nil {
		t.Fatalf("%+v", s)
	}
}
