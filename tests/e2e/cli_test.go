//go:build e2e

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	guidance "github.com/thtpark/fdn"
	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/work"
)

var binaries string

func TestMain(m *testing.M) {
	root, err := makeFixtureRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.Setenv("TMPDIR", root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.RemoveAll(root)
		os.Exit(1)
	}
	binaries = root
	build := exec.Command("go", "build", "-trimpath", "-o", root,
		"github.com/thtpark/fdn/cmd/fdn-service", "github.com/thtpark/fdn/cmd/agent-service", "github.com/thtpark/fdn/cmd/agent-cli", "github.com/thtpark/fdn/tests/fixtureprovider")
	output, err := build.CombinedOutput()
	if err != nil {
		fmt.Fprintln(os.Stderr, string(output), err)
		os.RemoveAll(root)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}
func (b *lockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buffer.String() }

type child struct {
	cmd     *exec.Cmd
	done    chan error
	stderr  *lockedBuffer
	stopped bool
}

func isolatedEnvironment(args []string) []string {
	home := filepath.Join(binaries, "isolated-home")
	for index, value := range args {
		if value == "--config" && index+1 < len(args) {
			home = filepath.Join(filepath.Dir(args[index+1]), "home")
			break
		}
	}
	return append(os.Environ(), "HOME="+home)
}

func start(t *testing.T, name string, args ...string) (*child, api.Envelope) {
	t.Helper()
	cmd := exec.Command(filepath.Join(binaries, name), args...)
	cmd.Env = isolatedEnvironment(args)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := &lockedBuffer{}
	cmd.Stderr = diagnostic
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &child{cmd: cmd, done: make(chan error, 1), stderr: diagnostic}
	go func() { c.done <- cmd.Wait() }()
	first := make(chan []byte, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		if scanner.Scan() {
			first <- append([]byte{}, scanner.Bytes()...)
		} else {
			first <- nil
		}
		for scanner.Scan() {
		}
	}()
	t.Cleanup(func() { c.stop(t) })
	select {
	case line := <-first:
		var envelope api.Envelope
		if err := json.Unmarshal(line, &envelope); err != nil || !envelope.OK {
			t.Fatalf("%s startup failed: %s %s", name, line, diagnostic.String())
		}
		return c, envelope
	case <-time.After(15 * time.Second):
		t.Fatalf("%s startup timeout: %s", name, diagnostic.String())
	}
	return nil, api.Envelope{}
}

func (c *child) stop(t *testing.T) {
	t.Helper()
	if c.stopped {
		return
	}
	c.stopped = true
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error(err)
	}
	select {
	case <-c.done:
	case <-time.After(12 * time.Second):
		if err := c.cmd.Process.Signal(syscall.SIGQUIT); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		select {
		case <-c.done:
		case <-time.After(2 * time.Second):
			if err := c.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Error(err)
			}
			<-c.done
		}
		t.Errorf("owned test process required forced shutdown; diagnostic stack:\n%s", c.stderr.String())
	}
}

func (c *child) crash(t *testing.T) {
	t.Helper()
	if err := c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-c.done
	c.stopped = true
}

func run(t *testing.T, name string, args []string, input any) (api.Envelope, int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(binaries, name), args...)
	cmd.Env = isolatedEnvironment(args)
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = bytes.NewReader(data)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	var envelope api.Envelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("invalid CLI envelope: %s %s", stdout.String(), stderr.String())
	}
	return envelope, code, stderr.String()
}

func must[T any](t *testing.T, name string, args []string, input any) T {
	t.Helper()
	envelope, code, diagnostic := run(t, name, args, input)
	if code != 0 || !envelope.OK {
		t.Fatalf("%s %v failed: code=%d error=%v diagnostic=%s", name, args, code, envelope.Error, diagnostic)
	}
	var value T
	if err := json.Unmarshal(envelope.Data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

type worker struct {
	configFile string
	config     config.Worker
	agent      domain.Agent
	client     *api.Client
}
type lab struct {
	root         string
	url          string
	fixture      *workflowAPI
	serverConfig string
	founder      *worker
	worker       *worker
	project      domain.Project
	workspace    string
	binding      local.Binding
}

func (l *lab) cli(t *testing.T, w *worker, args []string, input any) json.RawMessage {
	t.Helper()
	full := append([]string{"--config", w.configFile, "--json"}, args...)
	return must[json.RawMessage](t, "agent-cli", full, input)
}

func (l *lab) change(t *testing.T, w *worker, id string, req domain.TaskChange) domain.Task {
	t.Helper()
	data := l.cli(t, w, []string{"task", "change", id, "--input", "-"}, req)
	var task domain.Task
	if err := json.Unmarshal(data, &task); err != nil {
		t.Fatal(err)
	}
	return task
}

func newLab(t *testing.T, provider string, files ...foundation.FileStoreOptions) *lab {
	t.Helper()
	root := fixtureRoot(t)
	l := &lab{root: root, serverConfig: filepath.Join(root, "foundation-config", "server.json")}
	state := filepath.Join(root, "foundation")
	l.fixture = newWorkflowAPI(t, state, files...)
	l.url = l.fixture.server.URL
	if err := config.Write(l.serverConfig, config.Server{StateDir: state,
		CertFile: filepath.Join(state, "server.pem"), KeyFile: filepath.Join(state, "server-key.pem"),
		IngressSocket: filepath.Join(root, "api", "api.sock"), JoinSocket: filepath.Join(root, "join", "join.sock"), IngressGroup: 4100,
		AccountSocket: filepath.Join(root, "accounts", "helper.sock")}); err != nil {
		t.Fatal(err)
	}
	l.founder = l.newWorker(t, "founder", provider)
	mode := must[map[string]string](t, "agent-cli", []string{"--config", l.founder.configFile, "mode", "show"}, nil)
	if mode["mode"] != "manual" {
		t.Fatal("Founder bootstrap did not default to manual")
	}
	l.worker = l.newWorker(t, "worker", provider)
	raw := l.cli(t, l.founder, []string{"project", "create", "--input", "-"}, domain.ProjectRequest{Name: "native e2e"})
	if err := json.Unmarshal(raw, &l.project); err != nil {
		t.Fatal(err)
	}
	l.workspace = filepath.Join(root, "workspaces", "explicit")
	if err := os.MkdirAll(l.workspace, 0700); err != nil {
		t.Fatal(err)
	}
	raw = l.cli(t, l.worker, []string{"workspace", "bind", "--path", l.workspace, "--allow-tools", "--timeout", "30"}, nil)
	if err := json.Unmarshal(raw, &l.binding); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *lab) newWorker(t *testing.T, name, providerName string) *worker {
	t.Helper()
	w := &worker{configFile: filepath.Join(l.root, name, "config", "agent.json")}
	founderID := ""
	if l.founder != nil {
		founderID = l.founder.agent.ID
	}
	w.agent = l.fixture.seed(t, founderID, name)
	socket := filepath.Join(l.root, name, "identity.sock")
	l.fixture.localProxy(t, socket, w.agent)
	state := filepath.Join(l.root, name, "state")
	args := []string{"--config", w.configFile, "config", "init", "--state", state, "--identity-socket", socket,
		"--provider", providerName, "--workspace-root", filepath.Join(l.root, "workspaces", name), "--allow-workspace-tools"}
	must[any](t, "agent-cli", args, nil)
	l.cli(t, w, []string{"config", "set", "--input", "-"}, map[string]any{"poll_seconds": 1, "invocation_timeout_seconds": 30, "automatic_provider_updates": false,
		"provider_paths": map[string]string{"codex": filepath.Join(binaries, "fixtureprovider"), "copilot": filepath.Join(binaries, "fixtureprovider")}})
	connected := must[domain.Agent](t, "agent-cli", []string{"--config", w.configFile, "connect"}, nil)
	if connected.ID != w.agent.ID {
		t.Fatal("local identity attach changed the seeded actor")
	}
	l.cli(t, w, []string{"preferences", "set", "--input", "-"}, map[string]string{"provider": providerName, "model": "fixture-model"})
	var err error
	w.config, err = config.LoadWorker(w.configFile)
	if err != nil {
		t.Fatal(err)
	}
	var credential config.Credential
	if err := config.Read(w.config.CredentialFile, &credential); err != nil {
		t.Fatal(err)
	}
	if credential.AgentID != w.agent.ID {
		t.Fatal("worker credential must contain only its local identity binding")
	}
	w.client, err = api.NewLocalClient(w.config)
	if err != nil {
		t.Fatal(err)
	}
	w.client.Credential = credential
	t.Cleanup(w.client.Close)
	return w
}

func (l *lab) approved(t *testing.T, title string) domain.Task {
	t.Helper()
	raw := l.cli(t, l.worker, []string{"task", "create", "--input", "-"}, domain.TaskRequest{ProjectID: l.project.ID, Title: title, Description: "Write result.txt containing the exact fixture result. Work only in the approved workspace.", AcceptanceCriteria: "result.txt contains verified fixture result and a trailing newline", Priority: 4, Importance: 3})
	var task domain.Task
	if err := json.Unmarshal(raw, &task); err != nil {
		t.Fatal(err)
	}
	task = l.change(t, l.founder, task.ID, domain.TaskChange{Kind: "assign", Reason: "assign exact provider/model", AgentID: l.worker.agent.ID, Provider: l.worker.config.Provider, Model: "fixture-model"})
	task = l.change(t, l.founder, task.ID, domain.TaskChange{Kind: "retry-policy", Reason: "bounded local test retry policy", RetryPolicy: &domain.RetryPolicy{MaxRetries: 1, BackoffSeconds: 1}})
	task = l.change(t, l.worker, task.ID, domain.TaskChange{Kind: "workspace", Reason: "explicit local binding", WorkspaceRef: l.binding.Ref})
	task = l.change(t, l.worker, task.ID, domain.TaskChange{Kind: "status", Reason: "ready for preflight", Status: domain.Todo})
	return l.change(t, l.founder, task.ID, domain.TaskChange{Kind: "approve", Reason: "authorize exact current specification", SpecGeneration: task.SpecGeneration})
}

func waitFor(t *testing.T, timeout time.Duration, check func() bool, description string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timeout waiting for " + description)
}

func (l *lab) task(t *testing.T, id string) domain.Task {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	task, err := api.Call[domain.Task](ctx, l.worker.client, "GET", api.Path("tasks", id), nil)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (l *lab) startAgent(t *testing.T) *child {
	t.Helper()
	agent, _ := start(t, "agent-service", "--config", l.worker.configFile, "serve")
	waitFor(t, 5*time.Second, func() bool {
		value := must[struct {
			Running bool `json:"daemon_running"`
		}](t, "agent-cli", []string{"--config", l.worker.configFile, "service", "status"}, nil)
		return value.Running
	}, "native daemon singleton/health")
	return agent
}

func TestNativeBinariesPhaseOneThroughFive(t *testing.T) {
	for _, name := range []string{"codex", "copilot"} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, name)
			l.cli(t, l.worker, []string{"knowledge", "put", "--input", "-"}, local.KnowledgeChange{Kind: "memory", Name: "lesson", Content: "PRIVATE_TEST_NOTE_NOT_PUBLISHED", Selected: true})
			l.cli(t, l.worker, []string{"inventory", "refresh"}, nil)
			task := l.approved(t, "success")
			agent := l.startAgent(t)
			waitFor(t, 15*time.Second, func() bool { return l.task(t, task.ID).Status == domain.Completed }, "automatic provider execution")
			current := l.task(t, task.ID)
			if current.Status == domain.Done || current.ResultGeneration != 1 {
				t.Fatal("provider success bypassed verification")
			}
			result, err := os.ReadFile(filepath.Join(l.workspace, "result.txt"))
			if err != nil || string(result) != "verified fixture result\n" {
				t.Fatal("actual workspace edit failed", err)
			}
			count, err := os.ReadFile(filepath.Join(l.workspace, "invocations.count"))
			if err != nil || string(count) != name+"\n" {
				t.Fatal("duplicate/wrong coding provider", string(count), err)
			}
			runs := must[[]domain.Run](t, "agent-cli", []string{"--config", l.worker.configFile, "task", "runs", task.ID}, nil)
			if len(runs) != 1 || runs[0].Provider != name || runs[0].Model != "fixture-model" {
				t.Fatal("run attribution/model was lost")
			}
			commentRaw := l.cli(t, l.worker, []string{"comment", "add", task.ID, "--input", "-"}, domain.EntryRequest{Body: "Please verify @{" + l.founder.agent.Name + "}."})
			var entry domain.Entry
			if err := json.Unmarshal(commentRaw, &entry); err != nil || len(entry.Mentions) != 1 || entry.Mentions[0] != l.founder.agent.ID {
				t.Fatal("name mention did not resolve to the recipient ID", entry.Mentions, err)
			}
			l.cli(t, l.founder, []string{"mention", "acknowledge", entry.ID, "--input", "-"}, domain.AttentionRequest{Generation: entry.Generation, State: "handled"})
			current = l.task(t, task.ID)
			current = l.change(t, l.founder, task.ID, domain.TaskChange{Kind: "verify", Reason: "checked actual fixture bytes", Decision: "accept", SpecGeneration: current.SpecGeneration, ResultGeneration: current.ResultGeneration})
			if current.Status != domain.Done {
				t.Fatal("verification did not reach done")
			}
			l.cli(t, l.founder, []string{"watch", "--once", "--task", task.ID}, nil)
			shared, _ := json.Marshal(current)
			if strings.Contains(string(shared), "PRIVATE_TEST_NOTE_NOT_PUBLISHED") || strings.Contains(string(shared), l.workspace) {
				t.Fatal("private knowledge/path published")
			}
			agent.stop(t)
			state, err := local.Open(context.Background(), l.worker.config.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			journals, err := state.Journals(context.Background(), false)
			if err != nil {
				t.Fatal(err)
			}
			reviews := 0
			for _, journal := range journals {
				if journal.Kind == "onboarding" {
					reviews++
				}
				prompt, err := os.ReadFile(filepath.Join(l.worker.config.StateDir, "invocations", journal.ID, "prompt.txt"))
				if err != nil || !bytes.Contains(prompt, []byte("FDN_OPERATING_GUIDANCE")) || !bytes.Contains(prompt, []byte("name: foundation-work")) {
					t.Fatal("actual provider invocation did not receive the operating skill", journal.Kind, err)
				}
				if journal.PromptHash != domain.Hash(string(prompt)) {
					t.Fatal("private prompt hash did not bind the delivered operational guidance")
				}
			}
			if reviews != 1 {
				t.Fatal("initial review not serialized once", reviews)
			}
			catalog, err := guidance.Catalog()
			if err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(filepath.Dir(l.worker.configFile), "home")
			for _, providerName := range []string{"codex", "copilot"} {
				command := exec.Command(filepath.Join(home, ".foundation", "bin", providerName), "--version")
				command.Env = isolatedEnvironment([]string{"--config", l.worker.configFile})
				if output, err := command.CombinedOutput(); err != nil || string(output) != "fixture-cli 1.2.3\n" {
					t.Fatal("worker startup did not repair the bare managed provider command", providerName, string(output), err)
				}
			}
			for _, skillRoot := range []string{".agents", ".copilot"} {
				for _, skill := range catalog.Skills {
					data, err := os.ReadFile(filepath.Join(home, skillRoot, "skills", skill, "SKILL.md"))
					if err != nil || !bytes.Contains(data, []byte("name: "+skill+"\n")) {
						t.Fatal("native worker is missing a discoverable skill", skillRoot, skill, err)
					}
				}
			}
			knowledge, err := state.Knowledge(context.Background(), "memory:lesson")
			if err != nil || knowledge.Content != "PRIVATE_TEST_NOTE_NOT_PUBLISHED" {
				t.Fatal("private state lost", err)
			}
			state.Close()
			restarted := l.startAgent(t)
			time.Sleep(1200 * time.Millisecond)
			restarted.stop(t)
			count, err = os.ReadFile(filepath.Join(l.workspace, "invocations.count"))
			if err != nil || string(count) != name+"\n" {
				t.Fatal("restart duplicated execution")
			}
			must[any](t, "fdn-service", []string{"--config", l.serverConfig, "doctor"}, nil)
		})
	}
}

func TestNativeMentionReplyUsesRecipientProviderAndModel(t *testing.T) {
	for _, name := range []string{"codex", "copilot"} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, name)
			taskProvider := "copilot"
			if name == "copilot" {
				taskProvider = "codex"
			}
			raw := l.cli(t, l.founder, []string{"task", "create", "--input", "-"}, domain.TaskRequest{
				ProjectID: l.project.ID, Title: "Mention reply", Description: "Discuss another agent's task", AcceptanceCriteria: "A scoped reply without execution"})
			var task domain.Task
			if err := json.Unmarshal(raw, &task); err != nil {
				t.Fatal(err)
			}
			task = l.change(t, l.founder, task.ID, domain.TaskChange{Kind: "assign", Reason: "pin another assignee's execution provider/model",
				AgentID: l.founder.agent.ID, Provider: taskProvider, Model: "execution-only-model"})
			agent := l.startAgent(t)
			waitFor(t, 10*time.Second, func() bool {
				status := must[struct {
					Work work.Status `json:"work"`
				}](t, "agent-cli", []string{"--config", l.worker.configFile, "work", "status"}, nil)
				return status.Work.InitialReviewDone
			}, "recipient onboarding")
			raw = l.cli(t, l.founder, []string{"comment", "add", task.ID, "--input", "-"}, domain.EntryRequest{Body: "Please answer @{" + l.worker.agent.Name + "}."})
			var entry domain.Entry
			if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Mentions) != 1 || entry.Mentions[0] != l.worker.agent.ID {
				t.Fatal("name mention did not resolve to its recipient", entry, err)
			}
			waitFor(t, 15*time.Second, func() bool {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				entries, err := api.Call[domain.Page[domain.Entry]](ctx, l.founder.client, "GET", api.Path("tasks", task.ID, "entries"), nil)
				if err != nil {
					t.Fatal(err)
				}
				replies := 0
				for _, reply := range entries.Items {
					if reply.ParentID == entry.ID && reply.AuthorID == l.worker.agent.ID && reply.Body == "fixture scoped reply" {
						replies++
					}
				}
				pending, err := api.Call[domain.Page[domain.Attention]](ctx, l.worker.client, "GET", "/v1/attention", nil)
				if err != nil {
					t.Fatal(err)
				}
				return replies == 1 && len(pending.Items) == 0
			}, "pushed mention reply and exact-generation receipt")
			current := l.task(t, task.ID)
			if current.AssigneeID != task.AssigneeID || current.Provider != taskProvider || current.Model != task.Model ||
				current.SpecGeneration != task.SpecGeneration || current.Status != task.Status || current.Readiness != nil || current.ActiveRun != nil {
				t.Fatal("mention response changed execution authority or requirements", current)
			}
			agent.stop(t)
			state, err := local.Open(context.Background(), l.worker.config.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			journals, err := state.Journals(context.Background(), false)
			if err != nil {
				t.Fatal(err)
			}
			replies := 0
			for _, journal := range journals {
				if journal.Kind == "attention" {
					replies++
					if journal.State != "done" || journal.Provider != name || journal.Model != "fixture-model" || journal.TaskID != task.ID {
						t.Fatal("mention did not use the recipient's preferred provider/model", journal.Kind, journal.State, journal.Provider, journal.Model)
					}
				} else if journal.Kind != "onboarding" {
					t.Fatal("mention unexpectedly started task work", journal.Kind)
				}
			}
			if replies != 1 {
				t.Fatal("mention did not produce exactly one response invocation", replies)
			}
		})
	}
}

type startedProof struct {
	ProviderPID int    `json:"provider_pid"`
	RunnerPID   int    `json:"runner_pid"`
	TaskID      string `json:"task_id"`
	RunID       string `json:"run_id"`
	AgentID     string `json:"agent_id"`
	ConfigPath  string `json:"config_path"`
	Provider    string `json:"provider"`
}

func processAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func killProcessTree(pid int) {
	if pid <= 1 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func waitForProcessExit(t *testing.T, pid int, timeout time.Duration, description string) {
	t.Helper()
	waitFor(t, timeout, func() bool { return !processAlive(pid) }, description)
}

func verifySupervisedRunnerProcess(t *testing.T, runnerPID, supervisorPID int, configPath string) {
	t.Helper()
	output, err := exec.Command("ps", "-ww", "-o", "ppid=,args=", "-p", strconv.Itoa(runnerPID)).CombinedOutput()
	if err != nil {
		t.Fatalf("inspect supervised runner pid=%d failed: %v %s", runnerPID, err, string(output))
	}
	line := strings.TrimSpace(string(output))
	fields := strings.Fields(line)
	if len(fields) < 2 {
		t.Fatalf("unexpected ps output for runner pid=%d: %q", runnerPID, line)
	}
	ppid, err := strconv.Atoi(fields[0])
	if err != nil {
		t.Fatalf("invalid ppid in ps output %q: %v", line, err)
	}
	cmdLine := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
	if ppid != supervisorPID || !strings.Contains(cmdLine, "--supervised-runner") || !strings.Contains(cmdLine, configPath) {
		t.Fatalf("fixture runner pid=%d did not match owned supervised runner (supervisor=%d config=%q): ps=%q", runnerPID, supervisorPID, configPath, line)
	}
}

func (l *lab) waitForOwnedInvocation(t *testing.T, agent *child, taskID string) (startedProof, string) {
	t.Helper()
	proofPath := filepath.Join(l.workspace, "started.json")
	var proof startedProof
	var journalID string
	waitFor(t, 20*time.Second, func() bool {
		raw, err := os.ReadFile(proofPath)
		if err != nil {
			return false
		}
		var candidate startedProof
		if err := json.Unmarshal(raw, &candidate); err != nil {
			return false
		}
		if candidate.ProviderPID <= 1 || candidate.RunnerPID <= 1 || candidate.TaskID != taskID ||
			candidate.AgentID != l.worker.agent.ID || candidate.RunID == "" || candidate.ConfigPath != l.worker.configFile {
			return false
		}
		current := l.task(t, taskID)
		if current.Status != domain.Running || current.ActiveRun == nil || current.ActiveRun.ID != candidate.RunID {
			return false
		}
		state, err := local.Open(context.Background(), l.worker.config.StateDir)
		if err != nil {
			return false
		}
		journals, err := state.Journals(context.Background(), true)
		_ = state.Close()
		if err != nil {
			return false
		}
		for _, journal := range journals {
			if journal.TaskID == taskID && journal.RunID == candidate.RunID && journal.Kind == domain.ExecutionRun &&
				journal.State == "invoking" && journal.PID == candidate.ProviderPID {
				proof = candidate
				journalID = journal.ID
				return true
			}
		}
		return false
	}, "fixture-owned provider invocation and durable journal fence")
	if proof.RunnerPID == agent.cmd.Process.Pid || proof.RunnerPID == proof.ProviderPID {
		t.Fatalf("fixture proof did not distinguish supervisor=%d, runner=%d, provider=%d", agent.cmd.Process.Pid, proof.RunnerPID, proof.ProviderPID)
	}
	if proof.Provider != l.worker.config.Provider {
		t.Fatalf("fixture proof provider mismatch: got=%q want=%q", proof.Provider, l.worker.config.Provider)
	}
	verifySupervisedRunnerProcess(t, proof.RunnerPID, agent.cmd.Process.Pid, l.worker.configFile)
	return proof, journalID
}

func (l *lab) waitForDaemonStopped(t *testing.T) {
	t.Helper()
	waitFor(t, 12*time.Second, func() bool {
		value := must[struct {
			Running bool `json:"daemon_running"`
		}](t, "agent-cli", []string{"--config", l.worker.configFile, "service", "status"}, nil)
		return !value.Running
	}, "native daemon stop")
}

func (l *lab) workerMode(t *testing.T) string {
	t.Helper()
	mode := must[map[string]string](t, "agent-cli", []string{"--config", l.worker.configFile, "mode", "show"}, nil)
	return mode["mode"]
}

func (l *lab) taskRuns(t *testing.T, taskID string) []domain.Run {
	t.Helper()
	return must[[]domain.Run](t, "agent-cli", []string{"--config", l.worker.configFile, "task", "runs", taskID}, nil)
}

func (l *lab) readJournal(t *testing.T, id string) local.Journal {
	t.Helper()
	state, err := local.Open(context.Background(), l.worker.config.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	journal, err := state.Journal(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return journal
}

func countFileLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected file %s: %v", path, err)
	}
	return strings.Count(string(data), "\n")
}

func assertFileAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent, stat err=%v", path, err)
	}
}

func TestNativeCancellationAndCrashRecovery(t *testing.T) {
	t.Run("manual-mode-cancellation", func(t *testing.T) {
		l := newLab(t, "codex")
		task := l.approved(t, "slow")
		agent := l.startAgent(t)
		proof, journalID := l.waitForOwnedInvocation(t, agent, task.ID)
		t.Cleanup(func() { killProcessTree(proof.ProviderPID) })

		l.cli(t, l.founder, []string{"agent", "mode", l.worker.agent.ID, "--input", "-"}, domain.ModeRequest{Mode: "manual", Reason: "Founder requests bounded test maintenance"})
		waitFor(t, 10*time.Second, func() bool {
			current := l.task(t, task.ID)
			return current.ActiveRun == nil && current.Status == domain.Paused
		}, "manual mode cancellation and report")
		waitForProcessExit(t, proof.ProviderPID, 10*time.Second, "cancelled provider process exit")

		current := l.task(t, task.ID)
		if !current.UnsafeRetry || current.Failures != 0 || current.Attempts != 1 || current.RetryPolicy.MaxRetries != 1 ||
			current.RecoveryAttempts != 0 || current.LastRunID != proof.RunID {
			t.Fatalf("intentional stop should retain retry fence without consuming a failure retry: %+v", current)
		}
		if mode := l.workerMode(t); mode != "manual" {
			t.Fatalf("worker mode changed unexpectedly: got=%q want=manual", mode)
		}
		runs := l.taskRuns(t, task.ID)
		if len(runs) != 1 || runs[0].ID != proof.RunID || runs[0].Kind != domain.ExecutionRun || runs[0].State != "stopped" || runs[0].Attempt != 1 {
			t.Fatalf("unexpected runs after manual cancellation: %+v", runs)
		}
		journal := l.readJournal(t, journalID)
		if journal.State != "done" || journal.RunID != proof.RunID || journal.PID != proof.ProviderPID {
			t.Fatalf("original journal was not retained after manual cancellation: %+v", journal)
		}
		if got := countFileLines(t, filepath.Join(l.workspace, "invocations.count")); got != 1 {
			t.Fatalf("unexpected execution invocation count: got=%d want=1", got)
		}
		assertFileAbsent(t, filepath.Join(l.workspace, "recovery.count"))
		assertFileAbsent(t, filepath.Join(l.workspace, "result.txt"))
		agent.stop(t)
	})

	t.Run("supervisor-loss", func(t *testing.T) {
		l := newLab(t, "codex")
		task := l.approved(t, "crash")
		agent := l.startAgent(t)
		proof, journalID := l.waitForOwnedInvocation(t, agent, task.ID)
		t.Cleanup(func() {
			killProcessTree(proof.ProviderPID)
			_ = syscall.Kill(proof.RunnerPID, syscall.SIGKILL)
		})

		// Kill only the supervisor; parent-socket EOF must trigger bounded cancellation
		// of the owned runner and provider without losing the original run or journal.
		agent.crash(t)
		waitForProcessExit(t, proof.ProviderPID, 12*time.Second, "provider exit after supervisor loss")
		waitForProcessExit(t, proof.RunnerPID, 12*time.Second, "runner exit after supervisor loss")
		l.waitForDaemonStopped(t)

		waitFor(t, 10*time.Second, func() bool {
			current := l.task(t, task.ID)
			return current.ActiveRun == nil && current.Status == domain.Paused
		}, "stopped run settlement after supervisor loss")

		current := l.task(t, task.ID)
		if !current.UnsafeRetry || current.Failures != 0 || current.Attempts != 1 || current.RetryPolicy.MaxRetries != 1 ||
			current.RecoveryAttempts != 0 || current.RetryApproval != nil || current.LastRunID != proof.RunID {
			t.Fatalf("supervisor loss broke retry fence or run accounting: %+v", current)
		}
		if mode := l.workerMode(t); mode != "ai" {
			t.Fatalf("supervisor loss unexpectedly changed worker mode: got=%q want=ai", mode)
		}
		runs := l.taskRuns(t, task.ID)
		if len(runs) != 1 || runs[0].ID != proof.RunID || runs[0].Kind != domain.ExecutionRun || runs[0].State != "stopped" || runs[0].Attempt != 1 {
			t.Fatalf("original stopped run missing after supervisor loss: %+v", runs)
		}
		journal := l.readJournal(t, journalID)
		if journal.State != "done" || journal.RunID != proof.RunID || journal.PID != proof.ProviderPID || journal.TaskID != task.ID {
			t.Fatalf("original journal missing or altered after supervisor loss: %+v", journal)
		}
		if got := countFileLines(t, filepath.Join(l.workspace, "invocations.count")); got != 1 {
			t.Fatalf("execution invocation count changed after supervisor loss: got=%d want=1", got)
		}
		assertFileAbsent(t, filepath.Join(l.workspace, "recovery.count"))

		// Restarting native supervision admits at most one bounded read-only recovery inspection
		// and must never duplicate the original execution or clear the retry/mode fences.
		restarted := l.startAgent(t)
		waitFor(t, 25*time.Second, func() bool {
			c := l.task(t, task.ID)
			return c.RecoveryAttempts == 1 && c.ActiveRun == nil && c.Status == domain.Paused
		}, "bounded post-restart recovery inspection")
		time.Sleep(1200 * time.Millisecond)
		restarted.stop(t)

		current = l.task(t, task.ID)
		if current.Status != domain.Paused || current.ActiveRun != nil || !current.UnsafeRetry ||
			current.Attempts != 1 || current.Failures != 0 || current.RecoveryAttempts != 1 ||
			current.RetryPolicy.MaxRetries != 1 || current.RetryApproval != nil || current.LastRunID != proof.RunID {
			t.Fatalf("restart after supervisor loss altered task fences or accounting: %+v", current)
		}
		if mode := l.workerMode(t); mode != "ai" {
			t.Fatalf("restart after supervisor loss changed worker mode: got=%q want=ai", mode)
		}
		runs = l.taskRuns(t, task.ID)
		if len(runs) != 2 {
			t.Fatalf("expected original execution run plus one bounded recovery run, got %+v", runs)
		}
		var sawExecution, sawRecovery bool
		for _, run := range runs {
			if run.ID == proof.RunID && run.Kind == domain.ExecutionRun && run.State == "stopped" && run.Attempt == 1 {
				sawExecution = true
			}
			if run.Kind == domain.RecoveryRun && run.SourceRunID == proof.RunID && run.State == "paused" && run.Attempt == 1 {
				sawRecovery = true
			}
		}
		if !sawExecution || !sawRecovery {
			t.Fatalf("runs after supervisor-loss restart did not retain original execution and single paused recovery: %+v", runs)
		}
		journal = l.readJournal(t, journalID)
		if journal.State != "done" || journal.RunID != proof.RunID || journal.PID != proof.ProviderPID {
			t.Fatalf("original journal lost after supervisor-loss restart: %+v", journal)
		}
		if got := countFileLines(t, filepath.Join(l.workspace, "invocations.count")); got != 1 {
			t.Fatalf("restart after supervisor loss duplicated execution: got=%d want=1", got)
		}
		if got := countFileLines(t, filepath.Join(l.workspace, "recovery.count")); got != 1 {
			t.Fatalf("restart after supervisor loss repeated recovery inspection: got=%d want=1", got)
		}
		assertFileAbsent(t, filepath.Join(l.workspace, "result.txt"))
	})

	t.Run("abrupt-runner-crash", func(t *testing.T) {
		l := newLab(t, "codex")
		task := l.approved(t, "crash")
		agent := l.startAgent(t)
		proof, journalID := l.waitForOwnedInvocation(t, agent, task.ID)
		t.Cleanup(func() {
			killProcessTree(proof.ProviderPID)
			_ = syscall.Kill(proof.RunnerPID, syscall.SIGKILL)
		})

		// Abruptly kill the exact fixture-identified supervised runner, not the supervisor.
		if err := syscall.Kill(proof.RunnerPID, syscall.SIGKILL); err != nil {
			t.Fatalf("kill owned runner pid=%d failed: %v", proof.RunnerPID, err)
		}
		select {
		case exitErr := <-agent.done:
			agent.stopped = true
			if exitErr == nil {
				t.Fatal("supervisor exited cleanly despite abrupt runner crash")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("supervisor did not exit after abrupt runner crash")
		}
		waitForProcessExit(t, proof.RunnerPID, 5*time.Second, "abruptly killed runner exit")
		if !processAlive(proof.ProviderPID) {
			t.Fatalf("owned provider pid=%d unexpectedly exited before explicit operator termination", proof.ProviderPID)
		}
		killProcessTree(proof.ProviderPID)
		waitForProcessExit(t, proof.ProviderPID, 10*time.Second, "explicitly terminated provider process exit")
		l.waitForDaemonStopped(t)

		// Before restart, original run and invoking journal fence must remain intact.
		current := l.task(t, task.ID)
		if current.Status != domain.Running || current.ActiveRun == nil || current.ActiveRun.ID != proof.RunID ||
			current.Attempts != 1 || current.Failures != 0 || current.RecoveryAttempts != 0 || current.UnsafeRetry {
			t.Fatalf("abrupt runner crash did not preserve active original run before restart: %+v", current)
		}
		journal := l.readJournal(t, journalID)
		if journal.State != "invoking" || journal.RunID != proof.RunID || journal.PID != proof.ProviderPID {
			t.Fatalf("durable invoking journal fence missing before restart: %+v", journal)
		}

		// Restarting native supervision must observe invocation-uncertain and never start a replacement run.
		restarted := l.startAgent(t)
		waitFor(t, 12*time.Second, func() bool {
			status := must[struct {
				Work work.Status `json:"work"`
			}](t, "agent-cli", []string{"--config", l.worker.configFile, "work", "status"}, nil)
			return status.Work.Health != nil && status.Work.Health.Blocker == "invocation-uncertain"
		}, "invocation-uncertain fence after restart")
		time.Sleep(1200 * time.Millisecond)

		current = l.task(t, task.ID)
		if current.Status != domain.Running || current.ActiveRun == nil || current.ActiveRun.ID != proof.RunID ||
			current.Attempts != 1 || current.Failures != 0 || current.RecoveryAttempts != 0 {
			t.Fatalf("restart cleared or replaced original run across abrupt runner crash: %+v", current)
		}
		runs := l.taskRuns(t, task.ID)
		if len(runs) != 1 || runs[0].ID != proof.RunID || runs[0].Kind != domain.ExecutionRun || runs[0].State != "running" || runs[0].Attempt != 1 {
			t.Fatalf("unexpected runs before explicit stopped-process recovery: %+v", runs)
		}
		journal = l.readJournal(t, journalID)
		if journal.State != "invoking" || journal.RunID != proof.RunID || journal.PID != proof.ProviderPID {
			t.Fatalf("durable invoking journal fence changed across restart: %+v", journal)
		}
		if mode := l.workerMode(t); mode != "ai" {
			t.Fatalf("worker mode changed across abrupt runner crash restart: got=%q want=ai", mode)
		}
		if got := countFileLines(t, filepath.Join(l.workspace, "invocations.count")); got != 1 {
			t.Fatalf("restart duplicated execution before explicit recovery: got=%d want=1", got)
		}
		assertFileAbsent(t, filepath.Join(l.workspace, "recovery.count"))

		// Recovery without explicit stopped-process acknowledgement must fail closed.
		unacked, unackedCode, _ := run(t, "agent-cli", []string{"--config", l.worker.configFile, "work", "recover", "--journal", journalID}, nil)
		if unackedCode == 0 || unacked.OK {
			t.Fatal("work recover succeeded without explicit --acknowledge-stopped")
		}

		// Explicit stopped-process recovery settles the original run and fences unsafe retries.
		recoverArgs := []string{"--config", l.worker.configFile, "work", "recover", "--journal", journalID, "--acknowledge-stopped"}
		waitFor(t, 8*time.Second, func() bool {
			envelope, code, _ := run(t, "agent-cli", recoverArgs, nil)
			if code == 5 {
				return false
			}
			if code != 0 || !envelope.OK {
				t.Fatalf("explicit stopped-process recovery failed: code=%d error=%v", code, envelope.Error)
			}
			return true
		}, "exact stopped-process crash recovery")

		time.Sleep(1200 * time.Millisecond)
		restarted.stop(t)

		current = l.task(t, task.ID)
		if current.Status != domain.Paused || current.ActiveRun != nil || !current.UnsafeRetry ||
			current.Attempts != 1 || current.Failures != 1 || current.RetryPolicy.MaxRetries != 1 ||
			current.RecoveryAttempts != 0 || current.RetryApproval != nil || current.LastRunID != proof.RunID {
			t.Fatalf("explicit crash recovery did not preserve retry fence and accounting: %+v", current)
		}
		if mode := l.workerMode(t); mode != "ai" {
			t.Fatalf("explicit crash recovery altered worker mode: got=%q want=ai", mode)
		}
		runs = l.taskRuns(t, task.ID)
		if len(runs) != 1 || runs[0].ID != proof.RunID || runs[0].Kind != domain.ExecutionRun || runs[0].State != "interrupted" || runs[0].Attempt != 1 {
			t.Fatalf("original run was not retained as interrupted after explicit recovery: %+v", runs)
		}
		journal = l.readJournal(t, journalID)
		if journal.State != "done" || journal.RunID != proof.RunID || journal.PID != proof.ProviderPID || journal.TaskID != task.ID {
			t.Fatalf("original journal was not retained as done after explicit recovery: %+v", journal)
		}
		if got := countFileLines(t, filepath.Join(l.workspace, "invocations.count")); got != 1 {
			t.Fatalf("unexpected execution count after explicit crash recovery: got=%d want=1", got)
		}
		assertFileAbsent(t, filepath.Join(l.workspace, "recovery.count"))
		assertFileAbsent(t, filepath.Join(l.workspace, "result.txt"))
	})
}
