package api

import (
	"encoding"
	"encoding/json"
	"fmt"
	"icaro/internal/accounts"
	"icaro/internal/githubapp"
	"icaro/internal/service/accountsvc"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/assist"
	astream "icaro/internal/assist/stream"
	"icaro/internal/bots"
	"icaro/internal/computer"
	"icaro/internal/container"
	"icaro/internal/hosts"
	"icaro/internal/integration"
	"icaro/internal/memory"
	"icaro/internal/preview"
	"icaro/internal/secrets"
	"icaro/internal/service"
	"icaro/internal/service/botsvc"
	"icaro/internal/service/updatesvc"
	"icaro/internal/session"
	"icaro/internal/store"
	"icaro/internal/update"
	"icaro/internal/usage"
	"icaro/internal/vault"
	"icaro/internal/workflow"
)

// TestWireMatchesDomain keeps the client's copy of the API contract in step
// with the daemon's: each apiclient type must encode to the same JSON shape
// as the domain type the API serves (ADR 0043). A failure names the pair
// and both shapes; change the apiclient type to match.
func TestWireMatchesDomain(t *testing.T) {
	pairs := []struct{ wire, domain any }{
		{apiclient.AcceptHandoffRequest{}, memory.RESTAccept{}},
		{apiclient.AgentStep{}, service.AgentStepInfo{}},
		{apiclient.AgentUsage{}, service.AgentUsageInfo{}},
		{apiclient.AssistantStats{}, assist.Stats{}},
		{apiclient.AssistantStatsGroup{}, assist.StatsGroup{}},
		{apiclient.Attachment{}, container.Attachment{}},
		{apiclient.Bot{}, bots.Bot{}},
		{apiclient.GitHubAppFlow{}, githubapp.Flow{}},
		{apiclient.GitHubAppInfo{}, githubapp.AppInfo{}},
		{apiclient.GitHubAppBegin{}, githubapp.BeginRequest{}},
		{apiclient.GitHubAppStatus{}, githubapp.Status{}},
		{apiclient.GitHubInstallation{}, githubapp.Installation{}},
		{apiclient.GitHubTokenError{}, githubapp.TokenError{}},
		{apiclient.CallStep{}, service.CallStepInfo{}},
		{apiclient.ChatApproval{}, assist.ApprovalInfo{}},
		{apiclient.ChatDetail{}, assist.ChatDetail{}},
		{apiclient.ChatDistill{}, assist.DistillInfo{}},
		{apiclient.ChatDraft{}, assist.DraftInfo{}},
		{apiclient.ChatInfo{}, assist.ChatInfo{}},
		{apiclient.ChatMemories{}, assist.ChatMemories{}},
		{apiclient.ChatMemoryRef{}, assist.MemoryRef{}},
		{apiclient.ChatMessage{}, assist.MessageInfo{}},
		{apiclient.ChatUsage{}, assist.Usage{}},
		{apiclient.CreateBotRequest{}, bots.CreateRequest{}},
		{apiclient.UpdateBotRequest{}, bots.UpdateRequest{}},
		{apiclient.BotLoginReset{}, bots.LoginReset{}},
		{apiclient.BotComputer{}, computer.Computer{}},
		{apiclient.Takeover{}, computer.Takeover{}},
		{apiclient.BotTab{}, computer.Tab{}},
		{apiclient.BrowserLogLine{}, computer.LogLine{}},
		{apiclient.BotThread{}, bots.Thread{}},
		{apiclient.BotMessage{}, bots.Message{}},
		{apiclient.BotDelivery{}, bots.Delivery{}},
		{apiclient.BotThreadDetail{}, bots.ThreadDetail{}},
		{apiclient.SendBotMessageRequest{}, bots.SendRequest{}},
		{apiclient.BotSendResult{}, bots.SendResult{}},
		{apiclient.CreateChatRequest{}, assist.CreateRequest{}},
		{apiclient.CreateSessionRequest{}, session.CreateRequest{}},
		{apiclient.CredentialInfo{}, integration.CredentialInfo{}},
		{apiclient.CredentialPlan{}, integration.CredentialPlan{}},
		{apiclient.Delivery{}, integration.DeliveryInfo{}},
		{apiclient.DeliveryOutcome{}, integration.Outcome{}},
		{apiclient.EventResult{}, integration.EventResult{}},
		{apiclient.Host{}, hosts.Host{}},
		{apiclient.User{}, accounts.User{}},
		{apiclient.NewUser{}, accounts.NewUser{}},
		{apiclient.UserUpdate{}, accounts.Update{}},
		{apiclient.UserCreated{}, accountsvc.Created{}},
		{apiclient.HostListing{}, hosts.Listing{}},
		{apiclient.HostLogin{}, hosts.Login{}},
		{apiclient.HostResult{}, hosts.HostResult{}},
		{apiclient.HostWorkflow{}, hosts.Workflow{}},
		{apiclient.ImportMemoryRequest{}, memory.RESTImport{}},
		{apiclient.IngestMemoryRequest{}, memory.RESTIngest{}},
		{apiclient.Integration{}, integration.IntegrationInfo{}},
		{apiclient.IntegrationStatus{}, integration.Status{}},
		{apiclient.IntegrationSummary{}, integration.IntegrationSummary{}},
		{apiclient.LoadError{}, integration.LoadError{}},
		{apiclient.ManifestIssue{}, integration.Issue{}},
		{apiclient.Memory{}, memory.Memory{}},
		{apiclient.VaultAuditRecord{}, vault.AuditRecord{}},
		{apiclient.VaultGrant{}, vault.Grant{}},
		{apiclient.VaultInfo{}, vault.Info{}},
		{apiclient.MemoryEdge{}, memory.Edge{}},
		{apiclient.MemoryImportReport{}, memory.ImportReport{}},
		{apiclient.MemoryIngestReport{}, memory.IngestReport{}},
		{apiclient.MemoryProvenance{}, memory.Provenance{}},
		{apiclient.MemoryQueryResponse{}, memory.QueryResponse{}},
		{apiclient.MemoryScope{}, memory.Scope{}},
		{apiclient.PackStatus{}, integration.PackStatus{}},
		{apiclient.PreviewFinding{}, preview.Finding{}},
		{apiclient.PreviewInstance{}, store.PreviewInstance{}},
		{apiclient.PreviewLint{}, preview.LintResult{}},
		{apiclient.PushRequest{}, session.PushRequest{}},
		{apiclient.PushResult{}, session.PushResult{}},
		{apiclient.ResumedStep{}, integration.ResumedStep{}},
		{apiclient.Run{}, service.RunInfo{}},
		{apiclient.RunCheck{}, service.CheckInfo{}},
		{apiclient.Secret{}, secrets.Info{}},
		{apiclient.Session{}, session.Session{}},
		{apiclient.SessionExec{}, session.ExecInfo{}},
		{apiclient.Step{}, service.StepInfo{}},
		{apiclient.StepApproval{}, service.ApprovalInfo{}},
		{apiclient.StepAwait{}, service.AwaitInfo{}},
		{apiclient.StreamEvent{}, astream.Event{}},
		{apiclient.StreamUsage{}, astream.Usage{}},
		{apiclient.TriggerFields{}, service.TriggerFields{}},
		{apiclient.TriggerSpec{}, workflow.TriggerSpec{}},
		{apiclient.UIPrincipal{}, service.UIPrincipal{}},
		{apiclient.UpdateStatus{}, updatesvc.Status{}},
		{apiclient.UpdatePolicy{}, updatesvc.Policy{}},
		{apiclient.UpdateInstall{}, update.Install{}},
		{apiclient.UpdateInstallRecord{}, update.InstallRecord{}},
		{apiclient.UsageAlert{}, usage.Alert{}},
		{apiclient.UsageRecord{}, usage.Record{}},
		{apiclient.UsageReport{}, usage.Report{}},
		{apiclient.Workflow{}, service.WorkflowInfo{}},
		{apiclient.WorkflowAction{}, workflow.ActionInfo{}},
		{apiclient.WorkflowReporter{}, workflow.ReporterInfo{}},
		{apiclient.WorkflowEvent{}, workflow.EventInfo{}},
		{apiclient.WorkflowInput{}, workflow.InputInfo{}},
		{apiclient.WorkflowResult{}, integration.WorkflowResult{}},
		{apiclient.WorkflowVersion{}, service.VersionInfo{}},
		{apiclient.WriteMemoryRequest{}, memory.RESTWrite{}},
	}
	for _, p := range pairs {
		w, d := reflect.TypeOf(p.wire), reflect.TypeOf(p.domain)
		t.Run(w.Name(), func(t *testing.T) {
			ws, ds := jsonShape(w, map[reflect.Type]bool{}), jsonShape(d, map[reflect.Type]bool{})
			if ws != ds {
				t.Errorf("apiclient.%s does not match %s:\n wire:   %s\n domain: %s", w.Name(), d, ws, ds)
			}
		})
	}
}

var (
	timeType      = reflect.TypeOf(time.Time{})
	rawType       = reflect.TypeOf(json.RawMessage(nil))
	marshalerType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textType      = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
)

// jsonShape describes how encoding/json writes a value of type t: object
// keys with their options and value shapes, sorted, with embedded structs
// flattened. Types names do not matter, only the JSON they produce; a type
// with its own marshaller is opaque, so a pair that uses one must match by
// hand and is reported.
func jsonShape(t reflect.Type, seen map[reflect.Type]bool) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t == timeType:
		return "time"
	case t == rawType:
		return "raw"
	case t.Implements(marshalerType) || reflect.PointerTo(t).Implements(marshalerType) ||
		t.Implements(textType) || reflect.PointerTo(t).Implements(textType):
		return "custom(" + t.String() + ")"
	}
	switch t.Kind() {
	case reflect.Struct:
		if seen[t] {
			return "cycle"
		}
		seen[t] = true
		defer delete(seen, t)
		fields := structFields(t, seen)
		sort.Strings(fields)
		return "{" + strings.Join(fields, " ") + "}"
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return "bytes"
		}
		return "[" + jsonShape(t.Elem(), seen) + "]"
	case reflect.Map:
		return "map[" + jsonShape(t.Key(), seen) + "]" + jsonShape(t.Elem(), seen)
	case reflect.Interface:
		return "any"
	}
	return t.Kind().String()
}

func structFields(t reflect.Type, seen map[reflect.Type]bool) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct && !ft.Implements(marshalerType) && ft != timeType {
			out = append(out, structFields(ft, seen)...)
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, fmt.Sprintf("%s%s:%s", name, optSuffix(opts), jsonShape(f.Type, seen)))
	}
	return out
}

func optSuffix(opts string) string {
	if opts == "" {
		return ""
	}
	return "," + opts
}

// TestWireEnumsMatchDomain checks the client's copy of the API's string
// enums against the daemon's constants.
func TestWireEnumsMatchDomain(t *testing.T) {
	enums := []struct{ name, wire, domain string }{
		{"RunQueued", apiclient.RunQueued, store.RunQueued},
		{"RunRunning", apiclient.RunRunning, store.RunRunning},
		{"RunWaiting", apiclient.RunWaiting, store.RunWaiting},
		{"RunSucceeded", apiclient.RunSucceeded, store.RunSucceeded},
		{"RunFailed", apiclient.RunFailed, store.RunFailed},
		{"RunCancelled", apiclient.RunCancelled, store.RunCancelled},
		{"WorkflowActive", apiclient.WorkflowActive, store.WorkflowActive},
		{"WorkflowDisabled", apiclient.WorkflowDisabled, store.WorkflowDisabled},
		{"WorkflowDraft", apiclient.WorkflowDraft, store.WorkflowDraft},
		{"PreviewPending", apiclient.PreviewPending, store.PreviewPending},
		{"PreviewRunning", apiclient.PreviewRunning, store.PreviewRunning},
		{"PreviewBlocked", apiclient.PreviewBlocked, store.PreviewBlocked},
		{"PreviewError", apiclient.PreviewError, store.PreviewError},
		{"PreviewStopped", apiclient.PreviewStopped, store.PreviewStopped},
		{"SessionCreating", apiclient.SessionCreating, session.StatusCreating},
		{"SessionRunning", apiclient.SessionRunning, session.StatusRunning},
		{"SessionQueued", apiclient.SessionQueued, session.StatusQueued},
		{"SessionStopped", apiclient.SessionStopped, session.StatusStopped},
		{"SessionOrphaned", apiclient.SessionOrphaned, session.StatusOrphaned},
		{"SessionError", apiclient.SessionError, session.StatusError},
		{"RoleUser", apiclient.RoleUser, store.RoleUser},
		{"RoleAssistant", apiclient.RoleAssistant, store.RoleAssistant},
		{"TurnQueued", apiclient.TurnQueued, store.TurnQueued},
		{"TurnRunning", apiclient.TurnRunning, store.TurnRunning},
		{"TurnDone", apiclient.TurnDone, store.TurnDone},
		{"TurnError", apiclient.TurnError, store.TurnError},
		{"TurnCancelled", apiclient.TurnCancelled, store.TurnCancelled},
		{"TurnInterrupted", apiclient.TurnInterrupted, store.TurnInterrupted},
		{"TurnRateLimited", apiclient.TurnRateLimited, store.TurnRateLimited},
		{"TurnAuthRequired", apiclient.TurnAuthRequired, store.TurnAuthRequired},
		{"EntryMessage", apiclient.EntryMessage, assist.EntryMessage},
		{"EntryStatus", apiclient.EntryStatus, assist.EntryStatus},
		{"EntryEvent", apiclient.EntryEvent, assist.EntryEvent},
		{"EntryDraft", apiclient.EntryDraft, assist.EntryDraft},
		{"EntryApproval", apiclient.EntryApproval, assist.EntryApproval},
		{"EntryMemory", apiclient.EntryMemory, assist.EntryMemory},
		{"KindSession", apiclient.KindSession, string(astream.KindSession)},
		{"KindText", apiclient.KindText, string(astream.KindText)},
		{"KindToolCall", apiclient.KindToolCall, string(astream.KindToolCall)},
		{"KindToolResult", apiclient.KindToolResult, string(astream.KindToolResult)},
		{"KindUsage", apiclient.KindUsage, string(astream.KindUsage)},
		{"KindRateLimited", apiclient.KindRateLimited, string(astream.KindRateLimited)},
		{"KindAuthRequired", apiclient.KindAuthRequired, string(astream.KindAuthRequired)},
		{"KindError", apiclient.KindError, string(astream.KindError)},
		{"KindDone", apiclient.KindDone, string(astream.KindDone)},
		{"ScopeRead", apiclient.ScopeRead, store.ScopeRead},
		{"ScopeWrite", apiclient.ScopeWrite, store.ScopeWrite},
		{"ScopeAdmin", apiclient.ScopeAdmin, store.ScopeAdmin},
		{"OriginCLI", apiclient.OriginCLI, memory.OriginCLI},
		{"TriggerCron", apiclient.TriggerCron, workflow.TriggerCron},
		{"VaultLogin", apiclient.VaultLogin, vault.KindLogin},
		{"BotActive", apiclient.BotActive, bots.StatusActive},
		{"BotPaused", apiclient.BotPaused, bots.StatusPaused},
		{"BotArchived", apiclient.BotArchived, bots.StatusArchived},
		{"ComputerStopped", apiclient.ComputerStopped, store.ComputerStopped},
		{"ComputerStarting", apiclient.ComputerStarting, store.ComputerStarting},
		{"ComputerRunning", apiclient.ComputerRunning, store.ComputerRunning},
		{"TakeoverRequested", apiclient.TakeoverRequested, computer.TakeoverRequested},
		{"TakeoverActive", apiclient.TakeoverActive, computer.TakeoverActive},
		{"TakeoverEnded", apiclient.TakeoverEnded, computer.TakeoverEnded},
		{"TakeoverReturned", apiclient.TakeoverReturned, computer.TakeoverReturned},
		{"TakeoverCancelled", apiclient.TakeoverCancelled, computer.TakeoverCancelled},
		{"TakeoverExpired", apiclient.TakeoverExpired, computer.TakeoverExpired},
		{"BotPause", apiclient.BotPause, botsvc.ActionPause},
		{"BotResume", apiclient.BotResume, botsvc.ActionResume},
		{"BotArchive", apiclient.BotArchive, botsvc.ActionArchive},
		{"DeliveryQueued", apiclient.DeliveryQueued, bots.DeliveryQueued},
		{"DeliveryStarting", apiclient.DeliveryStarting, bots.DeliveryStarting},
		{"DeliveryRunning", apiclient.DeliveryRunning, bots.DeliveryRunning},
		{"DeliveryCompleted", apiclient.DeliveryCompleted, bots.DeliveryCompleted},
		{"DeliveryFailed", apiclient.DeliveryFailed, bots.DeliveryFailed},
		{"DeliveryInterrupted", apiclient.DeliveryInterrupted, bots.DeliveryInterrupted},
		{"DeliveryCancelled", apiclient.DeliveryCancelled, bots.DeliveryCancelled},
		{"DeliveryWaiting", apiclient.DeliveryWaiting, bots.DeliveryWaiting},
		{"BotThreadMain", apiclient.BotThreadMain, bots.ThreadMain},
		{"BotThreadTask", apiclient.BotThreadTask, bots.ThreadTask},
		{"BotThreadClosed", apiclient.BotThreadClosed, bots.ThreadClosed},
		{"BotNewThread", apiclient.BotNewThread, bots.NewThread},
		{"BotMessageReply", apiclient.BotMessageReply, store.BotMessageReply},
		{"BotOriginPerson", apiclient.BotOriginPerson, bots.OriginPerson},
		{"BotOriginBot", apiclient.BotOriginBot, bots.OriginBot},
		{"BotOriginWorkflow", apiclient.BotOriginWorkflow, bots.OriginWorkflow},
		{"VaultToken", apiclient.VaultToken, vault.KindToken},
		{"VaultNote", apiclient.VaultNote, vault.KindNote},
		{"UpdateModeSelf", apiclient.UpdateModeSelf, update.ModeSelf},
		{"UpdateModePackageManager", apiclient.UpdateModePackageManager, update.ModePackageManager},
		{"UpdateModeUnsupported", apiclient.UpdateModeUnsupported, update.ModeUnsupported},
		{"UpdateInstalled", apiclient.UpdateInstalled, update.OutcomeInstalled},
		{"UpdateRolledBack", apiclient.UpdateRolledBack, update.OutcomeRolledBack},
		{"UpdateFailed", apiclient.UpdateFailed, update.OutcomeFailed},
	}
	for _, e := range enums {
		if e.wire != e.domain {
			t.Errorf("apiclient.%s = %q, the daemon uses %q", e.name, e.wire, e.domain)
		}
	}
	if got, want := strings.Join(apiclient.ImportFormats, ","), strings.Join(memory.ImportFormats(), ","); got != want {
		t.Errorf("apiclient.ImportFormats = %s, the daemon reads %s", got, want)
	}
	for _, s := range []string{store.RunQueued, store.RunRunning, store.RunWaiting, store.RunSucceeded, store.RunFailed, store.RunCancelled} {
		if apiclient.Terminal(s) != service.Terminal(s) {
			t.Errorf("Terminal(%q) = %v, the daemon says %v", s, apiclient.Terminal(s), service.Terminal(s))
		}
	}
}

func TestVaultKindsMatchDomain(t *testing.T) {
	if !slices.Equal(apiclient.VaultKinds, vault.Kinds()) {
		t.Fatalf("apiclient.VaultKinds = %v, the daemon has %v", apiclient.VaultKinds, vault.Kinds())
	}
}
