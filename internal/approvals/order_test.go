package approvals

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// TestEventOrder checks that the event approval.requested always comes
// before the event approval.resolved of the same approval. A client that
// gets them in the other order shows an approval that no longer waits,
// with no event that removes it.
func TestEventOrder(t *testing.T) {
	const rounds = 300
	asks := map[string]func(m *Manager, ctx context.Context){
		"network": func(m *Manager, ctx context.Context) {
			m.Ask(ctx, Request{Sandbox: "box", Host: "a.example", Port: 443})
		},
		"signature": func(m *Manager, ctx context.Context) {
			_, _, _ = m.AskSignature(ctx, Request{Sandbox: "box", SSH: &SSHSign{KeyFingerprint: "SHA256:a"}})
		},
		"kit": func(m *Manager, ctx context.Context) {
			_, _ = m.AskKit(ctx, Request{Sandbox: "box", Kit: &KitRequest{Identity: "k", Widenings: []KitWidening{{Kind: "network.runtime.allow", Type: "network-policy@2"}}}})
		},
	}
	for name, ask := range asks {
		t.Run(name, func(t *testing.T) {
			bus := events.NewBus(0)
			sub := bus.SubscribeBuffered(events.Filter{}, 2*rounds)
			defer sub.Close()
			m := newTestManager(&fakeRules{}, bus, time.Minute)
			done := make(chan struct{})
			go func() {
				defer close(done)
				for range rounds {
					ask(m, context.Background())
				}
			}()
			// This client answers each approval as soon as the list has it.
			for answered := 0; answered < rounds; {
				select {
				case <-done:
					t.Fatalf("the requests ended after %d answers", answered)
				default:
				}
				list := m.List()
				if len(list) == 0 {
					// With one processor, a loop with no pause stops the
					// request for 10 ms in each round.
					runtime.Gosched()
				}
				for _, p := range list {
					if _, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: ScopeOnce}); err != nil {
						t.Fatal(err)
					}
					answered++
				}
			}
			<-done
			waits := map[string]bool{}
			for range 2 * rounds {
				ev := <-sub.C
				p := ev.Data.(Pending)
				switch ev.Type {
				case events.TypeApprovalRequested:
					waits[p.ID] = true
				case events.TypeApprovalResolved:
					if !waits[p.ID] {
						t.Fatalf("event %d: the approval %s is resolved before the event of its request", ev.Seq, p.ID)
					}
					delete(waits, p.ID)
				}
			}
			if len(waits) != 0 {
				t.Errorf("%d approvals got no event of their result", len(waits))
			}
		})
	}
}
