package apps

import (
	"testing"

	"github.com/rogerwesterbo/k8slocalcli/internal/cluster"
)

// dev must clear the chart's 20Gi volume with an explicit null (leaving the
// key out keeps the chart's default, which needs a StorageClass).
func TestVictoriaMetricsStorage(t *testing.T) {
	for profile, want := range map[cluster.Profile]bool{cluster.ProfileDev: false, cluster.ProfileProduction: true} {
		env := &Env{Target: Target{Name: "t", Provider: cluster.ProviderTalos}, Profile: profile}
		v, err := vmValues(t.Context(), env, "")
		if err != nil {
			t.Fatal(err)
		}
		storage, set := v["vmsingle"].(map[string]any)["spec"].(map[string]any)["storage"]
		if !set || (storage != nil) != want {
			t.Errorf("%s: storage = %v (set %v), want a volume: %v", profile, storage, set, want)
		}
	}
}

func TestVictoriaMetricsCABundle(t *testing.T) {
	env := &Env{Target: Target{Name: "t", Provider: cluster.ProviderKind}}
	if v, _ := vmValues(t.Context(), env, ""); v["syncJob"] != nil {
		t.Errorf("no CA bundle, but syncJob = %v", v["syncJob"])
	}
	env.CABundle = "pem"
	if v, _ := vmValues(t.Context(), env, ""); v["syncJob"] == nil {
		t.Error("the sync job does not get the CA bundle")
	}
}

func TestVMHasResult(t *testing.T) {
	for in, ok := range map[string]bool{
		`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1798569957,"50"]}]}}`: true,
		`{"status":"success","data":{"resultType":"vector","result":[]}}`:                                        false,
		`{"status":"error","error":"boom"}`:                                                                      false,
		`not json`:                                                                                               false,
	} {
		if err := vmHasResult([]byte(in)); (err == nil) != ok {
			t.Errorf("vmHasResult(%s) = %v, want ok %v", in, err, ok)
		}
	}
}
