package service

import (
	"bytes"
	"testing"

	"icaro/internal/workflow"
)

func TestAgentProfileInfos(t *testing.T) {
	svc := New(Options{Agents: &workflow.AgentOptions{Profiles: []workflow.AgentProfile{
		{Name: "claude", Agent: "claude"}, {Name: "odd", Agent: "no-such-agent"},
	}}})
	infos := svc.AgentProfileInfos()
	if len(infos) != 2 || !infos[0].Default || infos[1].Default {
		t.Fatalf("infos %+v", infos)
	}
	// A known harness declares its params; an unknown one has none.
	if len(infos[0].Params) == 0 || infos[1].Params == nil || len(infos[1].Params) != 0 {
		t.Fatalf("params %+v", infos)
	}
	if !bytes.Contains(WorkflowSchemaJSON(), []byte(`"$schema"`)) {
		t.Fatal("workflow schema")
	}
}
