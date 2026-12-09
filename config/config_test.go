package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestLoadValid(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":  "111, 222",
		"ASG_BOT_ALLOWED_GROUPS": "123@g.us, 456@g.us",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"111", "222"}; !reflect.DeepEqual(cfg.AdminNumbers, want) {
		t.Fatalf("AdminNumbers = %#v, want %#v", cfg.AdminNumbers, want)
	}
	if want := []string{"123@g.us", "456@g.us"}; !reflect.DeepEqual(cfg.AllowedGroups, want) {
		t.Fatalf("AllowedGroups = %#v, want %#v", cfg.AllowedGroups, want)
	}
	if cfg.DBPath != "whatsmeow.db" || cfg.LogLevel != "INFO" {
		t.Fatalf("unexpected defaults: %#v", cfg)
	}
}

func TestLoadAccountabilityCalendarConfig(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":                            "111",
		"ASG_BOT_ALLOWED_GROUPS":                           "123@g.us",
		"ASG_BOT_ACCOUNTABILITY_GROUP":                     "123@g.us",
		"ASG_BOT_ACCOUNTABILITY_CALENDAR_ENABLED":          "true",
		"ASG_BOT_ACCOUNTABILITY_CALENDAR_ID":               "exercise@example.com",
		"ASG_BOT_ACCOUNTABILITY_CALENDAR_CHAT_ID":          "123@g.us",
		"ASG_BOT_ACCOUNTABILITY_CALENDAR_CREDENTIALS_FILE": "/data/calendar.json",
	}
	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AccountabilityCalendarEnabled ||
		cfg.AccountabilityCalendarID != "exercise@example.com" ||
		cfg.AccountabilityCalendarChatID != "123@g.us" ||
		cfg.AccountabilityCalendarCredentialsFile != "/data/calendar.json" {
		t.Fatalf("Calendar config = %#v", cfg)
	}
}

func TestLoadRejectsIncompleteAccountabilityCalendarConfig(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":                   "111",
		"ASG_BOT_ALLOWED_GROUPS":                  "123@g.us",
		"ASG_BOT_ACCOUNTABILITY_GROUP":            "123@g.us",
		"ASG_BOT_ACCOUNTABILITY_CALENDAR_ENABLED": "true",
	}
	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load() error = nil, want missing Calendar settings error")
	}
}

func TestLoadRequiresValues(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "admin numbers",
			env: map[string]string{
				"ASG_BOT_ALLOWED_GROUPS": "123@g.us",
			},
		},
		{
			name: "allowed groups",
			env: map[string]string{
				"ASG_BOT_ADMIN_NUMBERS": "111",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Load(func(key string) string { return tt.env[key] }); err == nil {
				t.Fatal("Load() error = nil, want required-value error")
			}
		})
	}
}

func TestLoadRejectsEmptyListEntries(t *testing.T) {
	tests := []struct {
		name string
		key  string
	}{
		{name: "admin numbers", key: "ASG_BOT_ADMIN_NUMBERS"},
		{name: "allowed groups", key: "ASG_BOT_ALLOWED_GROUPS"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{
				"ASG_BOT_ADMIN_NUMBERS":  "111",
				"ASG_BOT_ALLOWED_GROUPS": "123@g.us",
			}
			env[tt.key] += ", "

			if _, err := Load(func(key string) string { return env[key] }); err == nil {
				t.Fatal("Load() error = nil, want empty-entry error")
			}
		})
	}
}

func TestLoadValidatesAdminNumbers(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":  "+111",
		"ASG_BOT_ALLOWED_GROUPS": "123@g.us",
	}

	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load() error = nil, want invalid phone-number error")
	}
}

func TestLoadValidatesGroupJIDs(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":  "111",
		"ASG_BOT_ALLOWED_GROUPS": "family@g.us",
	}

	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load() error = nil, want invalid group-JID error")
	}
}

func TestLoadAcceptsSupportedLogLevels(t *testing.T) {
	for _, level := range []string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "DISABLED"} {
		t.Run(level, func(t *testing.T) {
			env := map[string]string{
				"ASG_BOT_ADMIN_NUMBERS":  "111",
				"ASG_BOT_ALLOWED_GROUPS": "123@g.us",
				"ASG_BOT_LOG_LEVEL":      " " + level + " ",
				"ASG_BOT_DB_PATH":        " custom.db ",
			}

			cfg, err := Load(func(key string) string { return env[key] })
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LogLevel != level || cfg.DBPath != "custom.db" {
				t.Fatalf("optional values not trimmed: %#v", cfg)
			}
		})
	}
}

func TestLoadRejectsUnsupportedLogLevel(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":  "111",
		"ASG_BOT_ALLOWED_GROUPS": "123@g.us",
		"ASG_BOT_LOG_LEVEL":      "verbose",
	}

	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load() error = nil, want unsupported log-level error")
	}
}

func TestLoadAPIDisabledByDefault(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":  "111",
		"ASG_BOT_ALLOWED_GROUPS": "123@g.us",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIEnabled {
		t.Fatal("APIEnabled = true, want false")
	}
	if cfg.APIAddr != "" || cfg.APIToken != "" || cfg.APITargetGroup != "" ||
		cfg.MeetNotificationGroup != "" || cfg.APIAllowedOrigins != nil {
		t.Fatalf("disabled API fields unexpectedly populated: %#v", cfg)
	}
}

func TestLoadAttendanceRequiresAPI(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":      "111",
		"ASG_BOT_ALLOWED_GROUPS":     "123@g.us",
		"ASG_BOT_ATTENDANCE_ENABLED": "true",
	}
	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load() error = nil, want attendance-requires-API error")
	}
}

func TestLoadValidEnabledAPI(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":       "111",
		"ASG_BOT_ALLOWED_GROUPS":      "123@g.us,456@g.us",
		"ASG_BOT_API_ENABLED":         "true",
		"ASG_BOT_MEET_CODE":           "jpy-ymgz-tdo",
		"ASG_BOT_API_TOKEN":           "01234567890123456789012345678901",
		"ASG_BOT_API_TARGET_GROUP":    "456@g.us",
		"ASG_BOT_API_ALLOWED_ORIGINS": " chrome-extension://abcdefghijklmnop ,chrome-extension://qrstuvwxyzabcdef ",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.APIEnabled {
		t.Fatal("APIEnabled = false, want true")
	}
	if cfg.APIAddr != "127.0.0.1:8080" {
		t.Fatalf("APIAddr = %q, want default", cfg.APIAddr)
	}
	if cfg.MeetCode != "jpy-ymgz-tdo" {
		t.Fatalf("MeetCode = %q, want configured meet code", cfg.MeetCode)
	}
	if cfg.APIToken != env["ASG_BOT_API_TOKEN"] ||
		cfg.APITargetGroup != "456@g.us" ||
		cfg.MeetNotificationGroup != "456@g.us" {
		t.Fatalf("unexpected API configuration: %#v", cfg)
	}
	wantOrigins := []string{"chrome-extension://abcdefghijklmnop", "chrome-extension://qrstuvwxyzabcdef"}
	if !reflect.DeepEqual(cfg.APIAllowedOrigins, wantOrigins) {
		t.Fatalf("APIAllowedOrigins = %#v, want %#v", cfg.APIAllowedOrigins, wantOrigins)
	}
}

func TestLoadRejectsInvalidEnabledAPI(t *testing.T) {
	valid := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":    "111",
		"ASG_BOT_ALLOWED_GROUPS":   "123@g.us",
		"ASG_BOT_API_ENABLED":      "true",
		"ASG_BOT_API_ADDR":         "127.0.0.1:9090",
		"ASG_BOT_MEET_CODE":        "jpy-ymgz-tdo",
		"ASG_BOT_API_TOKEN":        "01234567890123456789012345678901",
		"ASG_BOT_API_TARGET_GROUP": "123@g.us",
	}
	tests := []struct {
		name   string
		key    string
		value  string
		delete bool
	}{
		{name: "missing meet code", key: "ASG_BOT_MEET_CODE", delete: true},
		{name: "invalid meet code", key: "ASG_BOT_MEET_CODE", value: "JPY-YMGZ-TDO"},
		{name: "missing token", key: "ASG_BOT_API_TOKEN", delete: true},
		{name: "short token", key: "ASG_BOT_API_TOKEN", value: "too-short"},
		{name: "malformed address", key: "ASG_BOT_API_ADDR", value: "127.0.0.1"},
		{name: "malformed target", key: "ASG_BOT_API_TARGET_GROUP", value: "123@s.whatsapp.net"},
		{name: "target not allowed", key: "ASG_BOT_API_TARGET_GROUP", value: "456@g.us"},
		{name: "malformed origin", key: "ASG_BOT_API_ALLOWED_ORIGINS", value: "https://example.com"},
		{name: "origin with path", key: "ASG_BOT_API_ALLOWED_ORIGINS", value: "chrome-extension://abcdefghijklmnop/path"},
		{name: "empty origin entry", key: "ASG_BOT_API_ALLOWED_ORIGINS", value: "chrome-extension://abcdefghijklmnop,"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := make(map[string]string, len(valid))
			for key, value := range valid {
				env[key] = value
			}
			if tt.delete {
				delete(env, tt.key)
			} else {
				env[tt.key] = tt.value
			}

			if _, err := Load(func(key string) string { return env[key] }); err == nil {
				t.Fatal("Load() error = nil, want validation error")
			}
		})
	}
}

func TestLoadRejectsMalformedAPIEnabled(t *testing.T) {
	for _, value := range []string{"yes", "1", "t", "T", "0", "f", "F", "TRUE-ish"} {
		t.Run(value, func(t *testing.T) {
			env := map[string]string{
				"ASG_BOT_ADMIN_NUMBERS":    "111",
				"ASG_BOT_ALLOWED_GROUPS":   "123@g.us",
				"ASG_BOT_API_ENABLED":      value,
				"ASG_BOT_API_TOKEN":        "01234567890123456789012345678901",
				"ASG_BOT_API_TARGET_GROUP": "123@g.us",
			}

			if _, err := Load(func(key string) string { return env[key] }); err == nil {
				t.Fatal("Load() error = nil, want boolean validation error")
			}
		})
	}
}

func TestLoadAPIEnabledAcceptsCaseInsensitiveLiterals(t *testing.T) {
	for _, value := range []string{"false", "FALSE", " False "} {
		t.Run(value, func(t *testing.T) {
			env := map[string]string{
				"ASG_BOT_ADMIN_NUMBERS":  "111",
				"ASG_BOT_ALLOWED_GROUPS": "123@g.us",
				"ASG_BOT_API_ENABLED":    value,
				"ASG_BOT_MEET_CODE":      "not-used-when-disabled",
			}

			cfg, err := Load(func(key string) string { return env[key] })
			if err != nil {
				t.Fatal(err)
			}
			if cfg.APIEnabled {
				t.Fatal("APIEnabled = true, want false")
			}
		})
	}
}

func TestLoadLocalAssistantConfig(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":           "111",
		"ASG_BOT_ALLOWED_GROUPS":          "123@g.us",
		"ASG_BOT_API_ENABLED":             "false",
		"ASG_BOT_LOCAL_ASSISTANT_ENABLED": "true",
		"ASG_BOT_LOCAL_ASSISTANT_GROUP":   "123@g.us",
		"ASG_BOT_LOCAL_ASSISTANT_MODEL":   "qwen-test",
	}
	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.LocalAssistantEnabled ||
		cfg.LocalAssistantGroup != "123@g.us" ||
		cfg.LocalAssistantEndpoint !=
			"http://127.0.0.1:18081/v1/chat/completions" ||
		cfg.LocalAssistantModel != "qwen-test" {
		t.Fatalf("local assistant config = %#v", cfg)
	}
}

func TestLoadRejectsRemoteLocalAssistantEndpoint(t *testing.T) {
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":            "111",
		"ASG_BOT_ALLOWED_GROUPS":           "123@g.us",
		"ASG_BOT_API_ENABLED":              "false",
		"ASG_BOT_LOCAL_ASSISTANT_ENABLED":  "true",
		"ASG_BOT_LOCAL_ASSISTANT_GROUP":    "123@g.us",
		"ASG_BOT_LOCAL_ASSISTANT_ENDPOINT": "https://example.com/v1/chat/completions",
	}
	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load() error = nil, want localhost validation error")
	}
}

func TestLoadReadsJSONConfigAndEnvironmentOverridesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bot.json")
	contents := `{
		"adminNumbers": ["111", "222"],
		"allowedGroups": ["123@g.us"],
		"accountabilityGroup": "456@g.us",
		"dbPath": "from-file.db",
		"logLevel": "WARN",
		"apiEnabled": true,
		"apiAddr": "127.0.0.1:9090",
		"meetCode": "jpy-ymgz-tdo",
		"apiToken": "01234567890123456789012345678901",
		"apiTargetGroup": "123@g.us",
		"apiAllowedOrigins": ["chrome-extension://abcdefghijklmnop"]
	}`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"ASG_BOT_CONFIG_FILE": path,
		"ASG_BOT_LOG_LEVEL":   "ERROR",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccountabilityGroup != "456@g.us" {
		t.Fatalf("AccountabilityGroup = %q", cfg.AccountabilityGroup)
	}
	if want := []string{"123@g.us", "456@g.us"}; !reflect.DeepEqual(cfg.AllowedGroups, want) {
		t.Fatalf("AllowedGroups = %#v, want %#v", cfg.AllowedGroups, want)
	}
	if cfg.LogLevel != "ERROR" || cfg.DBPath != "from-file.db" {
		t.Fatalf("environment/file precedence failed: %#v", cfg)
	}
	if !cfg.APIEnabled || cfg.APIAddr != "127.0.0.1:9090" ||
		cfg.APITargetGroup != "123@g.us" ||
		cfg.MeetNotificationGroup != "123@g.us" ||
		!reflect.DeepEqual(cfg.APIAllowedOrigins, []string{"chrome-extension://abcdefghijklmnop"}) {
		t.Fatalf("API config not loaded from file: %#v", cfg)
	}
}

func TestLoadEnvironmentOverridesAccountabilityGroupFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bot.json")
	contents := `{
		"adminNumbers": ["111"],
		"allowedGroups": ["123@g.us"],
		"accountabilityGroup": "456@g.us"
	}`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"ASG_BOT_CONFIG_FILE":          path,
		"ASG_BOT_ACCOUNTABILITY_GROUP": "789@g.us",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccountabilityGroup != "789@g.us" {
		t.Fatalf("AccountabilityGroup = %q", cfg.AccountabilityGroup)
	}
	if want := []string{"123@g.us", "789@g.us"}; !reflect.DeepEqual(cfg.AllowedGroups, want) {
		t.Fatalf("AllowedGroups = %#v, want %#v", cfg.AllowedGroups, want)
	}
}

func TestLoadRejectsUnknownJSONConfigFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bot.json")
	if err := os.WriteFile(path, []byte(`{"adminNumbers":["111"],"allowedGroups":["123@g.us"],"typo":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(func(key string) string {
		if key == "ASG_BOT_CONFIG_FILE" {
			return path
		}
		return ""
	}); err == nil {
		t.Fatal("Load() error = nil, want unknown-field error")
	}
}

func TestLoadValidAttendanceConfig(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("private password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":             "111",
		"ASG_BOT_ALLOWED_GROUPS":            "123@g.us",
		"ASG_BOT_API_ENABLED":               "true",
		"ASG_BOT_MEET_CODE":                 "jpy-ymgz-tdo",
		"ASG_BOT_API_TOKEN":                 "01234567890123456789012345678901",
		"ASG_BOT_API_TARGET_GROUP":          "123@g.us",
		"ASG_BOT_ATTENDANCE_ENABLED":        "true",
		"ASG_BOT_ATTENDANCE_EMAIL":          " Owner@Example.com ",
		"ASG_BOT_ATTENDANCE_PASSWORD_HASH":  string(hash),
		"ASG_BOT_ATTENDANCE_SESSION_SECRET": "01234567890123456789012345678901",
	}

	cfg, err := Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AttendanceEnabled ||
		cfg.AttendanceEmail != "owner@example.com" ||
		cfg.AttendancePasswordHash != string(hash) ||
		cfg.AttendanceSessionSecret != env["ASG_BOT_ATTENDANCE_SESSION_SECRET"] {
		t.Fatalf("attendance config = %#v", cfg)
	}
}

func TestLoadRejectsShortAttendanceSessionSecret(t *testing.T) {
	valid := map[string]string{
		"ASG_BOT_ADMIN_NUMBERS":             "111",
		"ASG_BOT_ALLOWED_GROUPS":            "123@g.us",
		"ASG_BOT_API_ENABLED":               "true",
		"ASG_BOT_MEET_CODE":                 "jpy-ymgz-tdo",
		"ASG_BOT_API_TOKEN":                 "01234567890123456789012345678901",
		"ASG_BOT_API_TARGET_GROUP":          "123@g.us",
		"ASG_BOT_ATTENDANCE_ENABLED":        "true",
		"ASG_BOT_ATTENDANCE_EMAIL":          "owner@example.com",
		"ASG_BOT_ATTENDANCE_PASSWORD_HASH":  "legacy-value-is-accepted",
		"ASG_BOT_ATTENDANCE_SESSION_SECRET": "01234567890123456789012345678901",
	}
	env := make(map[string]string, len(valid))
	for key, value := range valid {
		env[key] = value
	}
	env["ASG_BOT_ATTENDANCE_SESSION_SECRET"] = "short"
	if _, err := Load(func(key string) string { return env[key] }); err == nil {
		t.Fatal("Load() error = nil, want invalid attendance configuration")
	}
}
