package stack

import (
	_ "embed"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/secrets"
)

const (
	prometheusPort = 9090
	grafanaPort    = 3000
)

//go:embed grafana/hobkeep.json
var grafanaDashboard []byte

func prometheusDir(l home.Layout) string { return filepath.Join(l.State, "prometheus") }
func grafanaDir(l home.Layout) string    { return filepath.Join(l.State, "grafana") }

// dashboardFiles are the config files of Prometheus and Grafana. JSON is
// valid YAML.
func dashboardFiles() (map[string][]byte, error) {
	prom, err := marshal(map[string]any{
		"global":     map[string]any{"scrape_interval": "15s", "scrape_timeout": "5s"},
		"rule_files": []string{"/etc/hobkeep/alerts.json"},
		"scrape_configs": []any{map[string]any{
			"job_name":       "hobkeep-edge",
			"authorization":  map[string]string{"credentials_file": "/run/secrets/edge-metrics-token"}, // #nosec G101 -- a file path, not a credential
			"static_configs": []any{map[string]any{"targets": []string{fmt.Sprintf("%s.%s:%d", edge.SubAdmin, edge.DefaultDomain, edge.DefaultPort)}}},
		}},
	})
	if err != nil {
		return nil, err
	}
	alerts, err := alertRules()
	if err != nil {
		return nil, err
	}
	source, err := marshal(map[string]any{
		"apiVersion": 1,
		"datasources": []any{map[string]any{
			"name": "hobkeep", "uid": "hobkeep", "type": "prometheus", "access": "proxy", "isDefault": true, "editable": false,
			"url": "http://" + ServicePrometheus + ":" + strconv.Itoa(prometheusPort),
		}},
	})
	if err != nil {
		return nil, err
	}
	provider, err := marshal(map[string]any{
		"apiVersion": 1,
		"providers": []any{map[string]any{
			"name": "hobkeep", "type": "file", "allowUiUpdates": false, "disableDeletion": true,
			"options": map[string]string{"path": "/etc/hobkeep/dashboards"},
		}},
	})
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"prometheus.json":        prom,
		"alerts.json":            alerts,
		"grafana-source.yaml":    source,
		"grafana-provider.yaml":  provider,
		"grafana-dashboard.json": grafanaDashboard,
	}, nil
}

// addDashboards adds Prometheus and Grafana to the services.
func addDashboards(p Params, services map[string]any, baseline func(string) map[string]any, coreNet func(...string) map[string]any, dns string) {
	l := p.Layout
	conf := func(name, at string) string { return filepath.Join(l.Config, name) + ":" + at + ":ro" }
	sec := func(name string) string { return filepath.Join(l.Secrets, name) + ":/run/secrets/" + name + ":ro" }

	prom := baseline("metrics")
	prom["image"] = p.Lock.Images[ServicePrometheus].Ref
	prom["command"] = []string{
		"--config.file=/etc/hobkeep/prometheus.json",
		"--storage.tsdb.path=/prometheus",
		"--storage.tsdb.retention.time=30d",
		"--storage.tsdb.retention.size=1GB",
		"--web.listen-address=:" + strconv.Itoa(prometheusPort),
	}
	prom["networks"] = map[string]any{NetCore: coreNet()}
	prom["dns"] = []string{dns}
	prom["volumes"] = []string{
		conf("prometheus.json", "/etc/hobkeep/prometheus.json"),
		conf("alerts.json", "/etc/hobkeep/alerts.json"),
		sec(secrets.EdgeMetricsToken),
		prometheusDir(l) + ":/prometheus:rw",
	}
	prom["depends_on"] = []string{ServiceEdge}
	prom["mem_limit"] = "512m"
	services[ServicePrometheus] = prom

	g := baseline("data")
	g["image"] = p.Lock.Images[ServiceGrafana].Ref
	g["networks"] = map[string]any{NetCore: coreNet()}
	g["dns"] = []string{dns}
	g["volumes"] = []string{
		conf("grafana-source.yaml", "/etc/hobkeep/provisioning/datasources/hobkeep.yaml"),
		conf("grafana-provider.yaml", "/etc/hobkeep/provisioning/dashboards/hobkeep.yaml"),
		conf("grafana-dashboard.json", "/etc/hobkeep/dashboards/hobkeep.json"),
		sec(secrets.GrafanaAdminPass),
		sec(secrets.GrafanaSecretKey),
		grafanaDir(l) + ":/var/lib/grafana:rw",
	}
	g["environment"] = grafanaEnv(p)
	g["depends_on"] = []string{ServicePrometheus}
	g["mem_limit"] = "768m"
	services[ServiceGrafana] = g
}

// grafanaEnv turns off everything that talks to the outside, sign-up,
// sharing and plugins. The network blocks the first too; this keeps Grafana
// from trying.
func grafanaEnv(p Params) map[string]string {
	return map[string]string{
		"HOME":                                      "/tmp",
		"GF_SERVER_HTTP_PORT":                       strconv.Itoa(grafanaPort),
		"GF_SERVER_ROOT_URL":                        fmt.Sprintf("http://%s.%s:%d/", edge.SubDash, edge.DefaultDomain, p.Port),
		"GF_PATHS_PROVISIONING":                     "/etc/hobkeep/provisioning",
		"GF_PATHS_LOGS":                             "/tmp",
		"GF_LOG_MODE":                               "console",
		"GF_SECURITY_ADMIN_USER":                    "admin",
		"GF_SECURITY_ADMIN_PASSWORD__FILE":          "/run/secrets/" + secrets.GrafanaAdminPass,
		"GF_SECURITY_SECRET_KEY__FILE":              "/run/secrets/" + secrets.GrafanaSecretKey,
		"GF_SECURITY_COOKIE_SAMESITE":               "strict",
		"GF_SECURITY_DISABLE_GRAVATAR":              "true",
		"GF_USERS_ALLOW_SIGN_UP":                    "false",
		"GF_USERS_ALLOW_ORG_CREATE":                 "false",
		"GF_AUTH_ANONYMOUS_ENABLED":                 "false",
		"GF_ANALYTICS_REPORTING_ENABLED":            "false",
		"GF_ANALYTICS_CHECK_FOR_UPDATES":            "false",
		"GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES":     "false",
		"GF_ANALYTICS_FEEDBACK_LINKS_ENABLED":       "false",
		"GF_NEWS_NEWS_FEED_ENABLED":                 "false",
		"GF_SNAPSHOTS_ENABLED":                      "false",
		"GF_SNAPSHOTS_EXTERNAL_ENABLED":             "false",
		"GF_PUBLIC_DASHBOARDS_ENABLED":              "false",
		"GF_PLUGINS_PLUGIN_ADMIN_ENABLED":           "false",
		"GF_PLUGINS_PREINSTALL_DISABLED":            "true",
		"GF_PLUGINS_PUBLIC_KEY_RETRIEVAL_DISABLED":  "true",
		"GF_UNIFIED_ALERTING_ENABLED":               "false",
		"GF_DASHBOARDS_DEFAULT_HOME_DASHBOARD_PATH": "/etc/hobkeep/dashboards/hobkeep.json",
	}
}
