//go:build integration

package contract

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
)

// TestContract_AgentPendingQuestion validates the pending-question read
// against openapi.yaml. The in-pod reader is replaced by canned documents of
// the shape it prints.
func TestContract_AgentPendingQuestion(t *testing.T) {
	asking := sampleAgentObj("vader")
	codex := sampleAgentObj("rey")
	codex.Spec.Runtime = "codex"
	quiet := sampleAgentObj("leia")
	hermes := sampleAgentObj("chewie")
	hermes.Spec.Runtime = "hermes"
	idle := sampleAgentObj("finn")
	waiting := sampleAgentObj("lando")
	// A prompt the harness drew on its own screen: nothing in the files, and
	// the screen is read because the caller (the administrator) also holds
	// agents:exec and the Agent is Running.
	prompted := sampleAgentObj("padme")
	prompted.Status.Phase = kyberv1.AgentPhaseRunning
	objs := []client.Object{prompted, subagentContractPod("padme"), waiting, subagentContractPod("lando"), asking, subagentContractPod("vader"), codex, subagentContractPod("rey"), quiet, subagentContractPod("leia"),
		hermes, subagentContractPod("chewie"), idle}

	reader := func(_ context.Context, pod, _ string, argv []string, _ io.Reader) ([]byte, []byte, error) {
		switch {
		case pod == "agent-leia", pod == "agent-padme":
			return []byte(`{"pending":false}`), nil, nil
		case pod == "agent-lando":
			// Waiting for input, question not readable: no text at all.
			return []byte(`{"pending":true,"id":"wait-11111111-2222-3333-4444-555555555555","kind":"other","questions":[]}`), nil, nil
		case pod == "agent-rey":
			// Codex is read by its own reader; the id is the call id.
			if len(argv) < 2 || argv[len(argv)-2] != "codex" {
				return nil, nil, errors.New("a Codex agent was not read by the Codex reader")
			}
			return []byte(`{"pending":true,"id":"call_0123456789abcdef","kind":"question","askedAt":"2026-12-28T20:11:30.704Z","questions":[` +
				`{"index":0,"text":"Which synthetic shape?","header":"Shape","options":[{"label":"Square"},{"label":"Circle"}],"multiSelect":false}]}`), nil, nil
		}
		return []byte(`{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-28T20:11:30.704Z","questions":[` +
			`{"index":0,"text":"Which synthetic colour?","header":"Colour","options":[{"label":"Teal","description":"Pick teal"},{"label":"Plum","description":"Pick plum"}],"multiSelect":false},` +
			`{"index":1,"text":"Which synthetic toppings?","options":[],"multiSelect":true}]}`), nil, nil
	}
	srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient:    fake.NewClientBuilder().WithScheme(newContractScheme(t)).WithObjects(objs...).Build(),
		APIKey:       contractAPIKey,
		Namespace:    contractNS,
		SubagentExec: reader,
		ScreenPromptExec: func(_ context.Context, pod, mode, _ string, _ io.Reader) ([]byte, []byte, error) {
			if pod != "agent-padme" || mode != "read" {
				return []byte(`{"pending": false}` + "\n"), nil, nil
			}
			return []byte(contractScreenPrompt), nil, nil
		},
	}
	h := srv.BuildHandler()

	for _, tc := range []struct {
		name string
		path string
		want int
	}{
		{"pending on Claude Code", "/api/v1/agents/vader/pending-question", http.StatusOK},
		{"a prompt on the harness's screen", "/api/v1/agents/padme/pending-question", http.StatusOK},
		{"waiting, question not readable", "/api/v1/agents/lando/pending-question", http.StatusOK},
		{"pending on Codex", "/api/v1/agents/rey/pending-question", http.StatusOK},
		{"nothing pending", "/api/v1/agents/leia/pending-question", http.StatusOK},
		{"not reported by runtime", "/api/v1/agents/chewie/pending-question", http.StatusOK},
		{"no running pod", "/api/v1/agents/finn/pending-question", http.StatusConflict},
		{"unknown agent", "/api/v1/agents/nobody/pending-question", http.StatusNotFound},
		{"stream on a runtime that is not read", "/api/v1/agents/chewie/pending-question?stream=1", http.StatusOK},
		{"stream before the agent runs", "/api/v1/agents/finn/pending-question?stream=1", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := validateContract(t, h, authedReq(t, http.MethodGet, tc.path, nil))
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}

	t.Run("stream", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/vader/pending-question?stream=1", "PendingQuestionStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" || lines[0]["pending"] != true {
			t.Fatalf("stream lines = %v", lines)
		}
	})
	t.Run("a prompt is kind prompt with a detail", func(t *testing.T) {
		rr := validateContract(t, h, authedReq(t, http.MethodGet, "/api/v1/agents/padme/pending-question", nil))
		for _, part := range []string{`"kind":"prompt"`, `"id":"screen-0123456789abcdef"`, `"detail":"/tmp/synthetic\nFiles here can run code without asking."`, `{"label":"Yes, I trust this folder"}`} {
			if !strings.Contains(rr.Body.String(), part) {
				t.Errorf("body lacks %s: %s", part, rr.Body.String())
			}
		}
	})
	t.Run("stream with a prompt", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/padme/pending-question?stream=1", "PendingQuestionStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" || lines[0]["kind"] != "prompt" || lines[0]["askedAt"] != nil {
			t.Fatalf("stream lines = %v", lines)
		}
	})
	t.Run("stream while waiting without a readable question", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/lando/pending-question?stream=1", "PendingQuestionStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" || lines[0]["pending"] != true || lines[0]["kind"] != "other" || lines[0]["questions"] != nil || lines[0]["askedAt"] != nil {
			t.Fatalf("stream lines = %v", lines)
		}
	})
	t.Run("stream with nothing pending", func(t *testing.T) {
		lines := validateSubagentStream(t, h, "/api/v1/agents/leia/pending-question?stream=1", "PendingQuestionStreamLine", 1)
		if len(lines) != 1 || lines[0]["type"] != "snapshot" || lines[0]["pending"] != false {
			t.Fatalf("stream lines = %v", lines)
		}
	})

	t.Run("bad stream value", func(t *testing.T) {
		rr := validateContractResponseOnly(t, h, authedReq(t, http.MethodGet, "/api/v1/agents/vader/pending-question?stream=yes", nil))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
		}
	})
}

// contractScreenPrompt is kyber-screen-prompt's `read` line for a prompt.
const contractScreenPrompt = `{"pending": true, "id": "screen-0123456789abcdef", "title": "Trust this folder?", "detail": "/tmp/synthetic\nFiles here can run code without asking.", "options": ["No, exit", "Yes, I trust this folder"], "cursor": 0}` + "\n"

// TestContract_AgentPendingQuestionAnswer validates the answer route against
// openapi.yaml. The reader and the in-pod script are replaced by canned
// output: the script's result is chosen by the agent's name. The still_open
// and unconfirmed results take the route's full 10 s confirmation window, so
// they are covered beside the handler (pkg/api) and here by the schema only.
func TestContract_AgentPendingQuestionAnswer(t *testing.T) {
	hermes := sampleAgentObj("chewie")
	hermes.Spec.Runtime = "hermes"
	codex := sampleAgentObj("rey")
	codex.Spec.Runtime = "codex"
	hermes.Status.Phase, codex.Status.Phase = kyberv1.AgentPhaseRunning, kyberv1.AgentPhaseRunning
	objs := []client.Object{hermes, subagentContractPod("chewie"), codex, subagentContractPod("rey"), sampleAgentObj("finn")}
	for _, name := range []string{"vader", "leia", "lando", "luke", "han", "poe", "padme"} {
		agent := sampleAgentObj(name)
		agent.Status.Phase = kyberv1.AgentPhaseRunning
		objs = append(objs, agent, subagentContractPod(name))
	}

	const asked = `{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-28T20:11:30.704Z","questions":[` +
		`{"index":0,"text":"Which synthetic colour?","header":"Colour","options":[{"label":"Teal"},{"label":"Plum"}],"multiSelect":false},` +
		`{"index":1,"text":"Which synthetic toppings?","options":[{"label":"Cheese"},{"label":"Olives"}],"multiSelect":true}]}`
	sent := map[string]bool{}
	reader := func(_ context.Context, pod, _ string, _ []string, _ io.Reader) ([]byte, []byte, error) {
		switch {
		case pod == "agent-leia", pod == "agent-padme":
			return []byte(`{"pending":false}`), nil, nil
		case sent[pod]:
			return []byte(`{"pending":false}`), nil, nil
		}
		return []byte(asked), nil, nil
	}
	script := func(_ context.Context, pod, _ string, stdin io.Reader) ([]byte, []byte, error) {
		if _, err := io.ReadAll(stdin); err != nil {
			return nil, nil, err
		}
		switch pod {
		case "agent-lando":
			return []byte("not_on_screen\n"), nil, nil
		case "agent-luke":
			return []byte("unsupported\n"), nil, nil
		case "agent-poe":
			return []byte("partly_sent\n"), nil, nil
		case "agent-han":
			return nil, []byte("runuser: failed to execute /usr/local/bin/kyber-answer-question: No such file or directory\n"), errors.New("command terminated with exit code 127")
		}
		sent[pod] = true
		return []byte("sent\n"), nil, nil
	}
	srv := &api.Server{SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient:         fake.NewClientBuilder().WithScheme(newContractScheme(t)).WithObjects(objs...).Build(),
		APIKey:            contractAPIKey,
		Namespace:         contractNS,
		SubagentExec:      reader,
		PendingAnswerExec: script,
		// padme shows a prompt on its screen until it is answered.
		ScreenPromptExec: func(_ context.Context, pod, mode, _ string, _ io.Reader) ([]byte, []byte, error) {
			switch {
			case pod != "agent-padme" || sent[pod]:
				return []byte(`{"pending": false}` + "\n"), nil, nil
			case mode == "answer":
				sent[pod] = true
				return []byte("sent\n"), nil, nil
			}
			return []byte(contractScreenPrompt), nil, nil
		},
	}
	h := srv.BuildHandler()

	type answer = map[string]any
	both := map[string]any{"id": "toolu_01SyntheticAsk", "answers": []answer{{"index": 0, "option": 1}, {"index": 1, "options": []int{0, 1}, "text": "extra olives"}}}
	text := map[string]any{"id": "toolu_01SyntheticAsk", "answers": []answer{{"index": 0, "text": "plum,\nplease"}, {"index": 1, "options": []int{}, "text": "none"}}}
	promptText := map[string]any{"id": "screen-0123456789abcdef", "answers": []answer{{"index": 0, "text": "yes"}}}
	promptOption := map[string]any{"id": "screen-0123456789abcdef", "answers": []answer{{"index": 0, "option": 1}}}

	for _, tc := range []struct {
		name, agent string
		body        any
		want        int
		result      string
	}{
		{"sent and closed", "vader", both, http.StatusOK, "closed"},
		{"text answers on Codex", "rey", text, http.StatusOK, "closed"},
		{"typing stopped part-way", "poe", both, http.StatusOK, "partly_sent"},
		{"text for a prompt", "padme", promptText, http.StatusUnprocessableEntity, "unsupported"},
		{"an option of a prompt", "padme", promptOption, http.StatusOK, "closed"},
		{"nothing pending", "leia", both, http.StatusConflict, "question_changed"},
		{"not on screen", "lando", both, http.StatusConflict, "not_on_screen"},
		{"agent not running", "finn", both, http.StatusConflict, "agent_not_running"},
		{"unsupported", "luke", both, http.StatusUnprocessableEntity, "unsupported"},
		{"image too old", "han", both, http.StatusNotImplemented, "runtime_image_too_old"},
		{"runtime without an answerer", "chewie", both, http.StatusNotImplemented, "not_implemented"},
		{"unknown agent", "nobody", both, http.StatusNotFound, "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := validateContract(t, h, authedReq(t, http.MethodPost, "/api/v1/agents/"+tc.agent+"/pending-question/answer", tc.body))
			if rr.Code != tc.want || !strings.Contains(rr.Body.String(), `"`+tc.result+`"`) {
				t.Fatalf("status %d, want %d %s: %s", rr.Code, tc.want, tc.result, rr.Body.String())
			}
		})
	}

	for name, body := range map[string]any{
		"unknown field":   map[string]any{"id": "toolu_01SyntheticAsk", "answers": []answer{{"index": 0, "option": 1}}, "runtime": "codex"},
		"no index":        map[string]any{"id": "toolu_01SyntheticAsk", "answers": []answer{{"option": 1}}},
		"blank text":      map[string]any{"id": "toolu_01SyntheticAsk", "answers": []answer{{"index": 0, "text": " "}}},
		"option and text": map[string]any{"id": "toolu_01SyntheticAsk", "answers": []answer{{"index": 0, "option": 1, "text": "plum"}}},
	} {
		t.Run("bad body: "+name, func(t *testing.T) {
			rr := validateContractResponseOnly(t, h, authedReq(t, http.MethodPost, "/api/v1/agents/vader/pending-question/answer", body))
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
			}
		})
	}
}
