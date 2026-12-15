/* Package jellyfin is the little of Jellyfin's API the Media module uses
 * (1.108.0; design/appliances.md, decisions 62 and 67): whether it is up,
 * connecting (a password, once, for an API key), what is playing, and
 * pause, resume and stop.
 *
 * Written against Jellyfin 12.1's own controllers (ApiKeyController,
 * SessionController, UserController, SystemController, and
 * AuthorizationContext for the header). 12.0 turned the old ways of
 * sending a token off (X-Emby-Token, ?api_key=, the Emby header): the
 * token goes in `Authorization: MediaBrowser Token="..."`, with the
 * client's name and device, which Jellyfin needs to give a command's
 * sender a session of its own.
 *
 * Jellyfin runs on this machine, with its port on the machine's own
 * addresses (host networking), so this talks to 127.0.0.1.
 */
package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to one Jellyfin.
type Client struct {
	Base     string // http://127.0.0.1:8096
	DeviceID string // this panel, as Jellyfin's device list shows it
	Version  string // the panel's
	http     *http.Client
}

/* New makes a client. It follows no redirect (review, 1.109.0): a
 * password and a key go in its requests, and a redirect would carry them
 * wherever it pointed. */
func New(base, deviceID, version string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), DeviceID: deviceID, Version: version,
		http: &http.Client{Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// ErrNotAnswering is Jellyfin not listening, or not up yet.
var ErrNotAnswering = errors.New("Jellyfin is not answering")

// ErrRefused is Jellyfin refusing the key or the password.
var ErrRefused = errors.New("Jellyfin refused the panel's key")

// quote is a value in the MediaBrowser header: no quotes or commas in it.
func quote(s string) string {
	return `"` + strings.NewReplacer(`"`, "", `,`, " ", "\n", " ", "\r", " ").Replace(s) + `"`
}

func (c *Client) header(token string) string {
	h := "MediaBrowser Client=" + quote("Panel") + ", Device=" + quote("panel") +
		", DeviceId=" + quote(c.DeviceID) + ", Version=" + quote(c.Version)
	if token != "" {
		h += ", Token=" + quote(token)
	}
	return h
}

// HTTPError is an answer Jellyfin gave that was not a success.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("Jellyfin answered %d: %s", e.Status, e.Body)
	}
	return fmt.Sprintf("Jellyfin answered %d", e.Status)
}

func (c *Client) do(ctx context.Context, method, path, token string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.header(token))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var oe *net.OpError
		if errors.As(err, &oe) && oe.Op == "dial" {
			return ErrNotAnswering
		}
		return fmt.Errorf("Jellyfin: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrRefused
	case resp.StatusCode == http.StatusServiceUnavailable:
		// Starting, or migrating its database: it says so with a 503.
		return ErrNotAnswering
	case resp.StatusCode >= 300:
		text := strings.TrimSpace(string(b))
		if len(text) > 200 || strings.HasPrefix(text, "<") || strings.HasPrefix(text, "{") {
			text = ""
		}
		return &HTTPError{Status: resp.StatusCode, Body: text}
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("Jellyfin's answer could not be read: %v", err)
		}
	}
	return nil
}

// Info is what Jellyfin says of itself without a key.
type Info struct {
	ServerName             string `json:"ServerName"`
	Version                string `json:"Version"`
	StartupWizardCompleted *bool  `json:"StartupWizardCompleted"`
}

// PublicInfo is /System/Info/Public: up, and whether it has been set up.
func (c *Client) PublicInfo(ctx context.Context) (Info, error) {
	var in Info
	err := c.do(ctx, http.MethodGet, "/System/Info/Public", "", nil, &in)
	return in, err
}

/* Connect signs in as an administrator, makes an API key named app, signs
 * out, and returns the key (decision 67). The password is used for this
 * and nothing else. A key is made because a sign-in's token is a session:
 * it would show among the devices, and ends when somebody signs it out. */
func (c *Client) Connect(ctx context.Context, user, password, app string) (string, error) {
	var auth struct {
		AccessToken string `json:"AccessToken"`
		User        struct {
			Name   string `json:"Name"`
			Policy struct {
				IsAdministrator bool `json:"IsAdministrator"`
			} `json:"Policy"`
		} `json:"User"`
	}
	err := c.do(ctx, http.MethodPost, "/Users/AuthenticateByName", "",
		map[string]string{"Username": user, "Pw": password}, &auth)
	if errors.Is(err, ErrRefused) {
		return "", errors.New("Jellyfin did not accept that name and password")
	}
	if err != nil {
		return "", err
	}
	if auth.AccessToken == "" {
		return "", errors.New("Jellyfin signed in and gave no token")
	}
	// Signed out whatever happens next: the sign-in is not kept.
	defer func() {
		lctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c.do(lctx, http.MethodPost, "/Sessions/Logout", auth.AccessToken, nil, nil)
	}()
	if !auth.User.Policy.IsAdministrator {
		return "", fmt.Errorf("%s is not an administrator in Jellyfin; making a key needs one", user)
	}
	before, err := c.keys(ctx, auth.AccessToken, app)
	if err != nil {
		return "", err
	}
	// Jellyfin answers 204 and does not say the key: it is found in the list.
	if err := c.do(ctx, http.MethodPost, "/Auth/Keys?app="+url.QueryEscape(app), auth.AccessToken, nil, nil); err != nil {
		return "", fmt.Errorf("making the key: %w", err)
	}
	after, err := c.keys(ctx, auth.AccessToken, app)
	if err != nil {
		return "", err
	}
	for k := range after {
		if !before[k] {
			return k, nil
		}
	}
	return "", errors.New("Jellyfin made the key and it could not be found")
}

/* FirstAdmin makes a Jellyfin that has not been set up yet into one with
 * an administrator, user and password, and finishes its setup (1.108.0,
 * decided with the operator after the review: its setup page would
 * otherwise be open to the network until somebody finished it, and a
 * Jellyfin administrator can install code). The endpoints are open only
 * until setup is finished (FirstTimeSetupOrElevated); the panel reaches
 * them on 127.0.0.1 while the firewall keeps the port shut. */
func (c *Client) FirstAdmin(ctx context.Context, user, password string) error {
	// Asked first: it makes the first user, which the next call names.
	if err := c.do(ctx, http.MethodGet, "/Startup/User", "", nil, nil); err != nil {
		return fmt.Errorf("starting Jellyfin's setup: %w", err)
	}
	if err := c.do(ctx, http.MethodPost, "/Startup/User", "",
		map[string]string{"Name": user, "Password": password}, nil); err != nil {
		return fmt.Errorf("making Jellyfin's administrator: %w", err)
	}
	if err := c.do(ctx, http.MethodPost, "/Startup/Complete", "", nil, nil); err != nil {
		return fmt.Errorf("finishing Jellyfin's setup: %w", err)
	}
	return nil
}

// keys is the API keys named app.
func (c *Client) keys(ctx context.Context, token, app string) (map[string]bool, error) {
	var got struct {
		Items []struct {
			AccessToken string `json:"AccessToken"`
			AppName     string `json:"AppName"`
		} `json:"Items"`
	}
	if err := c.do(ctx, http.MethodGet, "/Auth/Keys", token, nil, &got); err != nil {
		return nil, fmt.Errorf("listing Jellyfin's keys: %w", err)
	}
	out := map[string]bool{}
	for _, k := range got.Items {
		if k.AppName == app && k.AccessToken != "" {
			out[k.AccessToken] = true
		}
	}
	return out, nil
}

// Revoke deletes the key, with the key itself (an API key is an administrator's).
func (c *Client) Revoke(ctx context.Context, key string) error {
	return c.do(ctx, http.MethodDelete, "/Auth/Keys/"+url.PathEscape(key), key, nil, nil)
}

// Session is one client, as the Media page and the Home card show it.
type Session struct {
	ID       string `json:"id"`
	User     string `json:"user,omitempty"`
	Client   string `json:"client,omitempty"`
	Device   string `json:"device,omitempty"`
	Title    string `json:"title,omitempty"`
	Subtitle string `json:"subtitle,omitempty"` // the series and episode, the artist
	Kind     string `json:"kind,omitempty"`     // Movie, Episode, Audio, ...
	Position int64  `json:"position,omitempty"` // seconds
	Length   int64  `json:"length,omitempty"`   // seconds
	Paused   bool   `json:"paused,omitempty"`
	Playing  bool   `json:"playing"`
	// Control says the client takes pause, resume and stop from elsewhere.
	Control bool      `json:"control"`
	Active  time.Time `json:"active,omitzero"`
}

type sessionDTO struct {
	ID                   string    `json:"Id"`
	UserName             string    `json:"UserName"`
	Client               string    `json:"Client"`
	DeviceName           string    `json:"DeviceName"`
	DeviceID             string    `json:"DeviceId"`
	LastActivityDate     time.Time `json:"LastActivityDate"`
	SupportsMediaControl bool      `json:"SupportsMediaControl"`
	NowPlayingItem       *struct {
		Name              string   `json:"Name"`
		Type              string   `json:"Type"`
		SeriesName        string   `json:"SeriesName"`
		ParentIndexNumber *int     `json:"ParentIndexNumber"`
		IndexNumber       *int     `json:"IndexNumber"`
		Album             string   `json:"Album"`
		Artists           []string `json:"Artists"`
		ProductionYear    int      `json:"ProductionYear"`
		RunTimeTicks      int64    `json:"RunTimeTicks"`
	} `json:"NowPlayingItem"`
	PlayState *struct {
		PositionTicks int64 `json:"PositionTicks"`
		IsPaused      bool  `json:"IsPaused"`
	} `json:"PlayState"`
}

const ticksPerSecond = 10_000_000

/* Sessions is the clients active in the last quarter of an hour, playing
 * or not, without the panel's own (the key's device). */
func (c *Client) Sessions(ctx context.Context, key string) ([]Session, error) {
	var got []sessionDTO
	if err := c.do(ctx, http.MethodGet, "/Sessions?activeWithinSeconds=900", key, nil, &got); err != nil {
		return nil, err
	}
	out := []Session{}
	for _, d := range got {
		if d.DeviceID == c.DeviceID {
			continue
		}
		s := Session{ID: d.ID, User: d.UserName, Client: d.Client, Device: d.DeviceName,
			Control: d.SupportsMediaControl, Active: d.LastActivityDate}
		if it := d.NowPlayingItem; it != nil {
			s.Playing, s.Title, s.Kind = true, it.Name, it.Type
			s.Length = it.RunTimeTicks / ticksPerSecond
			switch {
			case it.SeriesName != "":
				s.Subtitle = it.SeriesName
				if it.ParentIndexNumber != nil && it.IndexNumber != nil {
					s.Subtitle += fmt.Sprintf(", S%d E%d", *it.ParentIndexNumber, *it.IndexNumber)
				}
			case len(it.Artists) > 0:
				s.Subtitle = strings.Join(it.Artists, ", ")
				if it.Album != "" {
					s.Subtitle += " -- " + it.Album
				}
			case it.ProductionYear > 0:
				s.Subtitle = fmt.Sprint(it.ProductionYear)
			}
			if ps := d.PlayState; ps != nil {
				s.Position, s.Paused = ps.PositionTicks/ticksPerSecond, ps.IsPaused
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// Commands is what the panel sends a client, by the panel's name for it.
var Commands = map[string]string{"pause": "Pause", "resume": "Unpause", "stop": "Stop"}

// Command sends one of Commands to a session.
func (c *Client) Command(ctx context.Context, key, session, command string) error {
	cmd, ok := Commands[command]
	if !ok {
		return fmt.Errorf("%q is not a command the panel sends", command)
	}
	return c.do(ctx, http.MethodPost, "/Sessions/"+url.PathEscape(session)+"/Playing/"+cmd, key, nil, nil)
}

/* HardwareDecode is what the panel has Jellyfin decode on the graphics
 * chip when it turns hardware transcoding on (1.126.0): the codecs every
 * chip VA-API serves decodes, back to the oldest (the operator's Braswell
 * Celeron J3060). HEVC and AV1 are left for the operator to tick where his
 * chip has them: a codec ticked that the chip lacks fails the playback. */
var HardwareDecode = []string{"h264", "mpeg2video", "vc1", "vp8"}

/* UseVAAPI turns Jellyfin's hardware transcoding on, with VA-API on
 * device, when it is off ("none", or unset by an old release) -- and
 * leaves it as it is otherwise: then it is somebody's choice in Jellyfin.
 * Every other encoding setting is sent back as Jellyfin gave it. was is
 * what it was. */
func (c *Client) UseVAAPI(ctx context.Context, key, device string) (changed bool, was string, err error) {
	var enc map[string]any
	if err := c.do(ctx, http.MethodGet, "/System/Configuration/encoding", key, nil, &enc); err != nil {
		return false, "", err
	}
	if enc == nil {
		return false, "", errors.New("Jellyfin gave no encoding settings")
	}
	switch t := enc["HardwareAccelerationType"].(type) {
	case nil:
	case string:
		if t != "" && !strings.EqualFold(t, "none") {
			return false, t, nil
		}
		was = t
	default:
		return false, fmt.Sprint(t), nil
	}
	enc["HardwareAccelerationType"] = "vaapi"
	enc["VaapiDevice"] = device
	enc["EnableHardwareEncoding"] = true
	enc["HardwareDecodingCodecs"] = HardwareDecode
	if err := c.do(ctx, http.MethodPost, "/System/Configuration/encoding", key, enc, nil); err != nil {
		return false, was, err
	}
	return true, was, nil
}
