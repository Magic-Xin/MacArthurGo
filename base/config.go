package base

import (
	"MacArthurGo/internal/bot"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/pretty"
)

var Config = &Configuration{}

const defaultSoutuBotSimilarityThreshold = 45.0

const (
	DefaultChatUserRPM     = 1
	DefaultChatGroupRPM    = 3
	DefaultGroupSummaryDir = "data/group_summary"
)

type SignServerConfig struct {
	Address   string `json:"address"`
	AuthToken string `json:"authToken"`
}

// A bare base URL is sufficient for servers without a Bearer token.
func (s *SignServerConfig) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		*s = SignServerConfig{}
		return json.Unmarshal(data, &s.Address)
	}
	type settings SignServerConfig
	return json.Unmarshal(data, (*settings)(s))
}

// Configuration contains all runtime settings loaded from config.json.
// Runtime-only fields are excluded from JSON serialization.
type Configuration struct {
	Mutex      sync.RWMutex `json:"-"`
	ConfigPath string       `json:"-"`
	StartTime  int64        `json:"-"`

	SignServer SignServerConfig `json:"signserver"`
	Debug      bool             `json:"debug"`
	Address    string           `json:"address"`
	AuthToken  string           `json:"authToken"`
	Admin      int64            `json:"admin"`
	BannedList []int64          `json:"bannedList"`
	Plugins    struct {
		Corpus struct {
			Enable bool `json:"enable"`
			Rules  []struct {
				Segments []bot.Segment `json:"segments,omitempty"`
				Regexp   string        `json:"regexp"`
				Reply    string        `json:"reply"`
				IsReply  bool          `json:"isReply"`
				IsAt     bool          `json:"isAt"`
				Scene    string        `json:"scene"`
				Users    []int64       `json:"users"`
				Groups   []int64       `json:"groups"`
			} `json:"rules"`
		} `json:"corpus"`
		OriginPic struct {
			Enable bool     `json:"enable"`
			Args   []string `json:"args"`
		} `json:"originPic"`
		Repeat struct {
			Enable            bool    `json:"enable"`
			Times             int64   `json:"times"`
			Probability       float64 `json:"probability"`
			CommonProbability float64 `json:"commonProbability"`
		} `json:"repeat"`
		Bili struct {
			Enable      bool `json:"enable"`
			AiSummarize struct {
				Enable       bool `json:"enable"`
				GroupForward bool `json:"groupForward"`
			} `json:"aiSummarize"`
		} `json:"bili"`
		Poke struct {
			Enable bool     `json:"enable"`
			Args   []string `json:"args"`
		} `json:"poke"`
		Roll struct {
			Enable bool     `json:"enable"`
			Args   []string `json:"args"`
		} `json:"roll"`
		JM struct {
			Enable            bool   `json:"enable"`
			PDFPassword       string `json:"pdfPassword"`
			DataDir           string `json:"dataDir"`
			ServerDataDir     string `json:"serverDataDir,omitempty"`
			TimeoutSeconds    int    `json:"timeoutSeconds"`
			RetryTimes        int    `json:"retryTimes"`
			ImageWorkers      int    `json:"imageWorkers"`
			ChapterWorkers    int    `json:"chapterWorkers"`
			MaxConcurrentJobs int    `json:"maxConcurrentJobs"`
		} `json:"jm"`
		PicSearch struct {
			Enable            bool     `json:"enable"`
			Args              []string `json:"args"`
			GroupForward      bool     `json:"groupForward"`
			AllowPrivate      bool     `json:"allowPrivate"`
			HandleBannedHosts bool     `json:"handleBannedHosts"`
			ExpirationTime    int64    `json:"expirationTime"`
			IntervalTime      int64    `json:"intervalTime"`
			SauceNAOToken     string   `json:"sauceNAOToken"`
			ASCII2D           struct {
				CloudflareBypassURL string `json:"cloudflareBypassUrl"`
				ProxyURL            string `json:"proxyUrl"`
				TimeoutSeconds      int    `json:"timeoutSeconds"`
			} `json:"ascii2d"`
			SoutuBot struct {
				CloudflareBypassURL string  `json:"cloudflareBypassUrl"`
				ProxyURL            string  `json:"proxyUrl"`
				TimeoutSeconds      int     `json:"timeoutSeconds"`
				SimilarityThreshold float64 `json:"similarityThreshold"`
			} `json:"soutuBot"`
			GoogleLens struct {
				APIKey         string `json:"apiKey"`
				TimeoutSeconds int    `json:"timeoutSeconds"`
			} `json:"googleLens"`
		} `json:"picSearch"`
		Statics struct {
			Enable        bool              `json:"enable"`
			ChartArgsMap  map[string]string `json:"chartArgsMap"`
			RetentionDays int               `json:"retentionDays"`
			DataDir       string            `json:"dataDir"`
			Chart         struct {
				Width  int `json:"width"`
				Height int `json:"height"`
			} `json:"chart"`
		} `json:"statics"`
		GroupSummary struct {
			ModelArg string `json:"modelArg"`
			DataDir  string `json:"dataDir"`
		} `json:"groupSummary"`
		ChatAI struct {
			HistoryHours   int                       `json:"historyHours"`
			Enable         bool                      `json:"enable"`
			UserRPM        int                       `json:"userRPM"`
			GroupRPM       int                       `json:"groupRPM"`
			GroupWhitelist []int64                   `json:"groupWhitelist"`
			GroupProviders map[int64]map[string]bool `json:"groupProviders,omitempty"`
			UserWhitelist  []int64                   `json:"userWhitelist"`
			ChatGPT        struct {
				Enable bool     `json:"enable"`
				Args   []string `json:"args"`
				Model  string   `json:"model"`
				APIKey string   `json:"apiKey"`
			} `json:"chatGPT"`
			QWen struct {
				Enable bool     `json:"enable"`
				Args   []string `json:"args"`
				Model  string   `json:"model"`
				APIKey string   `json:"apiKey"`
			} `json:"qWen"`
			Gemini struct {
				Enable          bool              `json:"enable"`
				ArgsMap         map[string]string `json:"argsMap"`
				APIKey          string            `json:"apiKey"`
				ReasoningEffort struct {
					Flash string `json:"flash"`
					Pro   string `json:"pro"`
				} `json:"reasoningEffort"`
			} `json:"gemini"`
			Grok struct {
				Enable          bool     `json:"enable"`
				Args            []string `json:"args"`
				APIKey          string   `json:"apiKey"`
				ReasoningEffort string   `json:"reasoningEffort"`
			} `json:"grok"`
			Github struct {
				Enable  bool              `json:"enable"`
				ArgsMap map[string]string `json:"argsMap"`
				Token   string            `json:"token"`
			} `json:"github"`
			GroupForward bool `json:"groupForward"`
			PanGu        bool `json:"panGu"`
		} `json:"chatAI"`
		Waifu struct {
			Enable bool     `json:"enable"`
			Args   []string `json:"args"`
		} `json:"waifu"`
	} `json:"plugins"`
}

// ConfigPath returns the configured path from command-line arguments.
func ConfigPath(args []string) string {
	if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
		return args[0]
	}
	return "config.json"
}

// LoadConfig explicitly loads and validates configuration before plugins are
// registered. Keeping this out of init makes startup order deterministic and
// allows packages to be tested without a local config.json.
func LoadConfig(configPath string) error {
	var loaded Configuration
	loaded.Plugins.ChatAI.HistoryHours = 24
	loaded.Plugins.PicSearch.SoutuBot.SimilarityThreshold = defaultSoutuBotSimilarityThreshold
	if err := func() error {
		f, err := os.Open(configPath)
		if err != nil {
			return fmt.Errorf("open config %q: %w", configPath, err)
		}
		defer f.Close()

		decoder := json.NewDecoder(f)
		if err := decoder.Decode(&loaded); err != nil {
			return fmt.Errorf("decode config %q: %w", configPath, err)
		}
		if err := ensureJSONEOF(decoder); err != nil {
			return fmt.Errorf("decode config %q: %w", configPath, err)
		}
		return nil
	}(); err != nil {
		return err
	}
	chat := &loaded.Plugins.ChatAI
	if chat.UserRPM == 0 {
		chat.UserRPM = DefaultChatUserRPM
	}
	if chat.GroupRPM == 0 {
		chat.GroupRPM = DefaultChatGroupRPM
	}
	grok := &chat.Grok
	if len(grok.Args) == 0 {
		grok.Args = []string{"/gr"}
	}
	persist := false
	if grok.ReasoningEffort == "" {
		grok.ReasoningEffort = "medium"
		persist = true
	}
	gemini := &chat.Gemini
	if gemini.ReasoningEffort.Flash == "" {
		gemini.ReasoningEffort.Flash = "medium"
		persist = true
	}
	if gemini.ReasoningEffort.Pro == "" {
		gemini.ReasoningEffort.Pro = "medium"
		persist = true
	}
	groupSummary := &loaded.Plugins.GroupSummary
	if strings.TrimSpace(groupSummary.DataDir) == "" {
		groupSummary.DataDir = DefaultGroupSummaryDir
		persist = true
	}
	if err := loaded.Validate(); err != nil {
		return fmt.Errorf("validate config %q: %w", configPath, err)
	}
	if loaded.Plugins.ChatAI.GroupWhitelist == nil {
		loaded.Plugins.ChatAI.GroupWhitelist = []int64{}
	}
	if loaded.Plugins.ChatAI.UserWhitelist == nil {
		loaded.Plugins.ChatAI.UserWhitelist = []int64{}
	}

	loaded.ConfigPath = configPath
	loaded.StartTime = time.Now().Unix()
	if persist {
		if err := loaded.writeConfigLocked(); err != nil {
			return fmt.Errorf("persist config %q: %w", configPath, err)
		}
	}
	Config = &loaded

	log.Printf("Config %q loaded", configPath)
	return nil
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); errors.Is(err, io.EOF) {
		return nil
	} else if err != nil {
		return err
	}
	return errors.New("multiple JSON values are not allowed")
}

// ServerDirectory normalizes a shared directory for a file URI on the
// Milky host, which may use a different OS from this process.
func ServerDirectory(dir string) (string, error) {
	dir = strings.ReplaceAll(dir, "\\", "/")
	if len(dir) >= 3 && dir[1:3] == ":/" && (dir[0] >= 'A' && dir[0] <= 'Z' || dir[0] >= 'a' && dir[0] <= 'z') {
		dir = "/" + dir
	}
	if !path.IsAbs(dir) || strings.ContainsRune(dir, 0) {
		return "", errors.New("plugins.jm.serverDataDir must be absolute")
	}
	return path.Clean(dir), nil
}

func validBaseURL(address string) bool {
	parsed, err := url.Parse(address)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") &&
		parsed.Hostname() != "" && parsed.User == nil && parsed.RawQuery == "" &&
		!parsed.ForceQuery && parsed.Fragment == "" && address == strings.TrimSpace(address)
}

// Validate catches invalid settings before background workers start.
func (c *Configuration) Validate() error {
	if strings.TrimSpace(c.Address) == "" {
		return errors.New("address is required")
	}
	if !validBaseURL(c.Address) {
		return fmt.Errorf("address must be a Milky http:// or https:// base URL without credentials, query or fragment")
	}
	if address := strings.TrimSpace(c.SignServer.Address); address != "" && !validBaseURL(c.SignServer.Address) {
		return errors.New("signserver.address must be an http:// or https:// base URL without credentials, query or fragment")
	}
	if p := c.Plugins.Repeat.Probability; p < 0 || p > 1 {
		return errors.New("plugins.repeat.probability must be between 0 and 1")
	}
	if p := c.Plugins.Repeat.CommonProbability; p < 0 || p > 1 {
		return errors.New("plugins.repeat.commonProbability must be between 0 and 1")
	}
	if c.Plugins.PicSearch.ASCII2D.TimeoutSeconds < 0 {
		return errors.New("plugins.picSearch.ascii2d.timeoutSeconds cannot be negative")
	}
	if c.Plugins.PicSearch.SoutuBot.TimeoutSeconds < 0 {
		return errors.New("plugins.picSearch.soutuBot.timeoutSeconds cannot be negative")
	}
	if threshold := c.Plugins.PicSearch.SoutuBot.SimilarityThreshold; threshold < 0 || threshold > 100 {
		return errors.New("plugins.picSearch.soutuBot.similarityThreshold must be between 0 and 100")
	}
	if c.Plugins.PicSearch.GoogleLens.TimeoutSeconds < 0 {
		return errors.New("plugins.picSearch.googleLens.timeoutSeconds cannot be negative")
	}
	if h := c.Plugins.ChatAI.HistoryHours; h < 0 || h > 8760 {
		return errors.New("plugins.chatAI.historyHours must be between 0 and 8760")
	}
	// Each request must advance the refill deadline by at least one nanosecond.
	if rpm := c.Plugins.ChatAI.UserRPM; rpm < 0 || int64(rpm) > time.Minute.Nanoseconds() {
		return errors.New("plugins.chatAI.userRPM is outside the supported range")
	}
	if rpm := c.Plugins.ChatAI.GroupRPM; rpm < 0 || int64(rpm) > time.Minute.Nanoseconds() {
		return errors.New("plugins.chatAI.groupRPM is outside the supported range")
	}
	switch c.Plugins.ChatAI.Gemini.ReasoningEffort.Flash {
	case "", "minimal", "low", "medium", "high", "xhigh":
	default:
		return errors.New("plugins.chatAI.gemini.reasoningEffort.flash must be minimal, low, medium, high or xhigh")
	}
	switch c.Plugins.ChatAI.Gemini.ReasoningEffort.Pro {
	case "", "low", "medium", "high", "xhigh":
	default:
		return errors.New("plugins.chatAI.gemini.reasoningEffort.pro must be low, medium, high or xhigh")
	}
	switch c.Plugins.ChatAI.Grok.ReasoningEffort {
	case "", "low", "medium", "high", "xhigh":
	default:
		return errors.New("plugins.chatAI.grok.reasoningEffort must be low, medium, high or xhigh")
	}
	if c.Plugins.JM.Enable && strings.TrimSpace(c.Plugins.JM.PDFPassword) == "" {
		return errors.New("plugins.jm.pdfPassword is required when the plugin is enabled")
	}
	if dir := c.Plugins.JM.ServerDataDir; dir != "" {
		if _, err := ServerDirectory(dir); err != nil {
			return err
		}
	}
	if c.Plugins.JM.TimeoutSeconds < 0 {
		return errors.New("plugins.jm.timeoutSeconds cannot be negative")
	}
	if c.Plugins.JM.RetryTimes < 0 {
		return errors.New("plugins.jm.retryTimes cannot be negative")
	}
	if c.Plugins.JM.ImageWorkers < 0 {
		return errors.New("plugins.jm.imageWorkers cannot be negative")
	}
	if c.Plugins.JM.ChapterWorkers < 0 {
		return errors.New("plugins.jm.chapterWorkers cannot be negative")
	}
	if c.Plugins.JM.MaxConcurrentJobs < 0 {
		return errors.New("plugins.jm.maxConcurrentJobs cannot be negative")
	}
	return nil
}

// UpdateConfig persists the current configuration after serialization has
// succeeded, avoiding truncating a valid file when marshaling fails.
func (c *Configuration) UpdateConfig() error {
	c.Mutex.Lock()
	defer c.Mutex.Unlock()
	return c.writeConfigLocked()
}

// SetChatAIWhitelist persists the new membership before making it visible to readers.
func (c *Configuration) SetChatAIWhitelist(group bool, id int64, enabled bool) error {
	c.Mutex.Lock()
	defer c.Mutex.Unlock()
	chat := &c.Plugins.ChatAI
	if !group {
		return c.setMembershipLocked(&chat.UserWhitelist, id, enabled)
	}
	// A group-wide command resets individual exceptions, even when the
	// default membership already matches the requested state.
	previous, ok := chat.GroupProviders[id]
	if !ok {
		return c.setMembershipLocked(&chat.GroupWhitelist, id, enabled)
	}
	delete(chat.GroupProviders, id)
	var err error
	if slices.Contains(chat.GroupWhitelist, id) == enabled {
		err = c.writeConfigLocked()
	} else {
		err = c.setMembershipLocked(&chat.GroupWhitelist, id, enabled)
	}
	if err != nil {
		chat.GroupProviders[id] = previous
	}
	return err
}

// SetChatAIGroupProvider stores only exceptions to the group-wide default.
func (c *Configuration) SetChatAIGroupProvider(id int64, provider string, enabled bool) error {
	c.Mutex.Lock()
	defer c.Mutex.Unlock()
	chat := &c.Plugins.ChatAI
	previous := chat.GroupProviders
	group := maps.Clone(previous[id])
	defaultOn := slices.Contains(chat.GroupWhitelist, id)
	current, ok := group[provider]
	if (ok && current == enabled) || (!ok && defaultOn == enabled) {
		return nil
	}
	if defaultOn == enabled {
		delete(group, provider)
	} else {
		if group == nil {
			group = make(map[string]bool)
		}
		group[provider] = enabled
	}
	chat.GroupProviders = maps.Clone(previous)
	if len(group) == 0 {
		delete(chat.GroupProviders, id)
	} else {
		if chat.GroupProviders == nil {
			chat.GroupProviders = make(map[int64]map[string]bool)
		}
		chat.GroupProviders[id] = group
	}
	if err := c.writeConfigLocked(); err != nil {
		chat.GroupProviders = previous
		return err
	}
	return nil
}

func (c *Configuration) SetBanned(id int64, enabled bool) error {
	c.Mutex.Lock()
	defer c.Mutex.Unlock()
	return c.setMembershipLocked(&c.BannedList, id, enabled)
}

func (c *Configuration) setMembershipLocked(list *[]int64, id int64, enabled bool) error {
	previous := *list
	if slices.Contains(previous, id) == enabled {
		return nil
	}
	if enabled {
		*list = append(slices.Clone(previous), id)
	} else {
		*list = slices.DeleteFunc(slices.Clone(previous), func(value int64) bool { return value == id })
	}
	if err := c.writeConfigLocked(); err != nil {
		*list = previous
		return err
	}
	return nil
}

func (c *Configuration) writeConfigLocked() error {
	conf, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	conf = pretty.Pretty(conf)
	conf = append(conf, '\n')

	// Publish a complete file in one rename, including for concurrent readers.
	path := c.ConfigPath
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".macarthurgo-config-*")
	if err != nil {
		return fmt.Errorf("create temporary config: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(conf); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	log.Println("Config updated!")
	return nil
}
