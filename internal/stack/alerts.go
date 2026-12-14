package stack

import "fmt"

// alertRules are Prometheus's rules. The name of an alert is the sentence
// the dashboard shows. Nothing is sent anywhere.
func alertRules() ([]byte, error) {
	type rule struct {
		Alert string `json:"alert"`
		Expr  string `json:"expr"`
		For   string `json:"for,omitempty"`
	}
	refused := func(reasons string) string {
		return `hobkeep_edge_rejected_total{reason=~"` + reasons + `"}`
	}
	return marshal(map[string]any{"groups": []any{map[string]any{
		"name": "hobkeep", "interval": "15s",
		"rules": []rule{
			{"hobkeep-edge does not answer", `up{job="hobkeep-edge"} == 0`, "2m"},
			{"The hobkeep engine stopped measuring the machine",
				`count(count_over_time(hobkeep_host_memory_total_bytes[1d])) unless on() hobkeep_host_memory_total_bytes`, "5m"},
			{"The models cannot be reached", sinceQuarterHour(refused("upstream_error")) + " > 5", ""},
			{"Less than 10% free space for models", "hobkeep_models_disk_free_bytes / hobkeep_models_disk_total_bytes < 0.1", "5m"},
			{"Memory is nearly full", "hobkeep_host_memory_available_bytes / hobkeep_host_memory_total_bytes < 0.05", "5m"},
			{"The GPU is at 90 °C or more", "hobkeep_gpu_temperature_celsius >= 90", "5m"},
			{"Many requests without a valid API key", sinceQuarterHour(refused("key_invalid|key_missing_or_malformed|key_revoked|key_expired")) + " > 20", ""},
			{"Another website tried to use hobkeep", sinceQuarterHour(refused("bad_origin|cross_site")) + " > 0", ""},
		},
	}}})
}

// sinceQuarterHour is how much a counter grew in 15 minutes. increase()
// misses the first value of a new series, and these series begin with the
// first refusal.
func sinceQuarterHour(sel string) string {
	return fmt.Sprintf("sum(%[1]s - (last_over_time(%[1]s[1d] offset 15m) <= %[1]s or %[1]s * 0))", sel)
}
