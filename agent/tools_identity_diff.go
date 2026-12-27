package agent

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/Autumn-27/artex/traffic"
	actool "github.com/Autumn-27/norma/tool"
)

var (
	trafficProviderMu sync.RWMutex
	trafficProvider   func() *traffic.Traffic
)

// SetTrafficProvider installs (or, with nil, removes) the process-wide traffic
// store lookup used by domain tools such as diff_identity.
func SetTrafficProvider(f func() *traffic.Traffic) {
	trafficProviderMu.Lock()
	trafficProvider = f
	trafficProviderMu.Unlock()
}

// TrafficProvider returns the current traffic store lookup, or nil if unset.
func TrafficProvider() func() *traffic.Traffic {
	trafficProviderMu.RLock()
	defer trafficProviderMu.RUnlock()
	return trafficProvider
}

func currentTraffic() *traffic.Traffic {
	f := TrafficProvider()
	if f == nil {
		return nil
	}
	return f()
}

// DiffIdentityTool returns the read-only diff_identity tool for comparing two
// already-recorded traffic exchanges captured under different identities.
func (t *ToolSet) DiffIdentityTool() actool.CoreTool {
	return t.diffIdentity()
}

func (t *ToolSet) diffIdentity() actool.CoreTool {
	return readTool(
		"diff_identity",
		traffic.DiffIdentityDescription,
		traffic.DiffIdentitySchema(),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				BaselineID   string `json:"baseline_id"`
				ComparisonID string `json:"comparison_id"`
				Note         string `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf("decode arguments: " + err.Error()), nil
			}
			tr := currentTraffic()
			if tr == nil {
				return actool.Errorf("diff_identity is not available: traffic recording storage is not initialized"), nil
			}
			result, err := tr.DiffIdentity(a.BaselineID, a.ComparisonID, a.Note)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(result)
		},
	)
}
