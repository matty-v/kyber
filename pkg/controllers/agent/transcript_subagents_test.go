package agent

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/matty-v/kyber/pkg/subagents"
)

// The live subagent reader (pkg/subagents, MAT-231) runs inside the transcript
// tailer and must resolve exactly the projects roots the tailer ships from, in
// all three persistence layouts. pkg/subagents cannot import this package, so
// the agreement is pinned here.
func TestSubagentReaderSharesTheTailersContainerAndRoots(t *testing.T) {
	if subagents.ContainerName != TranscriptTailerContainerName {
		t.Fatalf("reader targets container %q, tailer is %q", subagents.ContainerName, TranscriptTailerContainerName)
	}
	roots := map[string]string{
		"TRANSCRIPT_ROOTFS_ROOT":  transcriptProjectsRootFSRoot,
		"TRANSCRIPT_OVERLAY_ROOT": transcriptProjectsOverlayRoot,
		"TRANSCRIPT_BIND_ROOT":    transcriptProjectsBindRoot,
	}
	for env, root := range roots {
		if want := fmt.Sprintf("(%q, %q)", env, root); !strings.Contains(subagents.HelperScript, want) {
			t.Errorf("reader default for %s is not the tailer's %s", env, root)
		}
	}

	// The Claude Code tailer is injected with those same variables, and the
	// reader inherits the container environment through exec.
	spec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}}}
	AppendTranscriptTailer(spec, TranscriptTailerConfig{AgentName: "alice", RuntimeImage: "runtime:test", Runtime: "claude-code"})
	tailer := mustInitContainerByName(t, spec, TranscriptTailerContainerName)
	for env, root := range roots {
		assertContainerEnv(t, tailer, env, root)
	}
	for _, m := range tailer.VolumeMounts {
		if m.Name == "persist" && !m.ReadOnly {
			t.Fatal("the reader relies on the tailer's agent-disk mount staying read-only")
		}
	}
}
