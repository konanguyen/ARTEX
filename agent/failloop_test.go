package agent

import (
	"strings"
	"testing"
)

func TestFailLoopGuardBlocksFourthIdenticalFailure(t *testing.T) {
	t.Parallel()
	g := NewFailLoopGuard(3)
	in1 := []byte(`{"command":"curl http://10.0.0.1","timeout_ms":5000}`)
	in1Reordered := []byte(`{"timeout_ms":5000, "command": "curl http://10.0.0.1"}`)
	errBody := []byte("curl: (7) Failed to connect\n\n[exit code 7]")

	for i := 1; i <= 3; i++ {
		if blocked, _ := g.Check("Bash", in1); blocked {
			t.Fatalf("attempt %d should not be blocked yet", i)
		}
		g.Record("Bash", in1, errBody, true)
	}

	blocked, msg := g.Check("Bash", in1Reordered)
	if !blocked || !strings.Contains(msg, "Repeated failure loop detected") {
		t.Fatalf("4th identical failure should be blocked, got blocked=%v msg=%q", blocked, msg)
	}

	// A different command is allowed immediately.
	other := []byte(`{"command":"curl http://10.0.0.1:8080"}`)
	if blocked, _ := g.Check("Bash", other); blocked {
		t.Fatal("different input should not be blocked")
	}

	// Recording a success clears the streak, allowing the original call again if needed later.
	g.Record("Bash", other, []byte("HTTP/1.1 200 OK"), false)
	if blocked, _ := g.Check("Bash", in1); blocked {
		t.Fatal("streak should reset after a successful tool call")
	}
}

func TestFailLoopGuardResetsOnDifferentError(t *testing.T) {
	t.Parallel()
	g := NewFailLoopGuard(3)
	in := []byte(`{"command":"probe"}`)
	g.Record("Bash", in, []byte("err A"), true)
	g.Record("Bash", in, []byte("err A"), true)
	g.Record("Bash", in, []byte("err B"), true)

	if blocked, _ := g.Check("Bash", in); blocked {
		t.Fatal("different error output should reset streak to 1")
	}
}
