package agent

import (
	"testing"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	pkgruntimes "github.com/matty-v/kyber/pkg/runtimes"
	_ "github.com/matty-v/kyber/pkg/runtimes/claudecode"
	_ "github.com/matty-v/kyber/pkg/runtimes/codex"
	_ "github.com/matty-v/kyber/pkg/runtimes/hermes"
)

// The consent setting reaches the runtime container as
// KYBER_SUBSCRIPTION_USAGE (MAT-237) on every registered runtime that declares
// subscription-limits, and on no other: enumerating the registry keeps a
// future runtime covered.
func TestBuildPodSpec_SubscriptionUsageEnv(t *testing.T) {
	on, off := true, false
	settings := []struct {
		name    string
		setting *kyberv1.AgentSubscriptionUsage
		want    string
	}{
		{"absent", nil, "on"},
		{"present without enabled", &kyberv1.AgentSubscriptionUsage{}, "on"},
		{"explicit on", &kyberv1.AgentSubscriptionUsage{Enabled: &on}, "on"},
		{"off", &kyberv1.AgentSubscriptionUsage{Enabled: &off}, "off"},
	}
	declaring := 0
	for _, rt := range pkgruntimes.All() {
		descriptor, ok := pkgruntimes.Describe(rt.Type())
		if !ok {
			t.Fatalf("runtime %q has no descriptor", rt.Type())
		}
		declares := descriptor.Supports(pkgruntimes.SubscriptionLimits)
		if declares {
			declaring++
		}
		for _, tc := range settings {
			t.Run(rt.Type()+"/"+tc.name, func(t *testing.T) {
				agent := testAgent()
				agent.Spec.Runtime = rt.Type()
				agent.Spec.SubscriptionUsage = tc.setting
				pod, err := BuildPodSpec(agent, testAdapter(), "node-01")
				if err != nil {
					t.Fatal(err)
				}
				got, found := "", false
				for _, env := range pod.Containers[0].Env {
					if env.Name == SubscriptionUsageEnvVar {
						if found {
							t.Fatalf("%s set twice", SubscriptionUsageEnvVar)
						}
						got, found = env.Value, true
					}
				}
				if found != declares {
					t.Fatalf("%s present = %v, runtime declares subscription-limits = %v", SubscriptionUsageEnvVar, found, declares)
				}
				if declares && got != tc.want {
					t.Fatalf("%s = %q, want %q", SubscriptionUsageEnvVar, got, tc.want)
				}
			})
		}
	}
	if declaring == 0 {
		t.Fatal("no registered runtime declares subscription-limits")
	}
	if SubscriptionUsageEnvVar != "KYBER_SUBSCRIPTION_USAGE" {
		t.Fatalf("env var name = %q; the in-pod pollers read KYBER_SUBSCRIPTION_USAGE", SubscriptionUsageEnvVar)
	}
}
