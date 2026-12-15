package apps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

/* Registry asks an image registry what is there (1.212.0): the tags of
 * an app's repository, and the digest one of them names. The standard
 * registry API, as podman speaks it: a bearer token when the registry
 * asks for one (Docker Hub always does, anonymously), the tag list a page
 * at a time, and the digest from a HEAD of the manifest -- which Docker
 * Hub does not count against its pull limits.
 *
 * Asked by the installer, which pulls images and so may reach the
 * registries; never from the browser or the web tier. */
type Registry struct {
	Client *http.Client
	/* Host is where a registry is asked: "registry-1.docker.io" for
	 * docker.io. A test's server instead. */
	Host func(registry string) string
	// Scheme is "https"; a test's "http".
	Scheme string
}

func (r Registry) client() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

/* splitImage is "docker.io/jellyfin/jellyfin" as the registry to ask and
 * the repository there: docker.io's own images are under "library/". */
func (r Registry) splitImage(image string) (base, repo string, err error) {
	host, repo, ok := strings.Cut(image, "/")
	if !ok || !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		return "", "", fmt.Errorf("%q does not name its registry", image)
	}
	if host == "docker.io" {
		if !strings.Contains(repo, "/") {
			repo = "library/" + repo
		}
		host = "registry-1.docker.io"
	}
	if r.Host != nil {
		host = r.Host(host)
	}
	scheme := r.Scheme
	if scheme == "" {
		scheme = "https"
	}
	return scheme + "://" + host, repo, nil
}

var challengeRE = regexp.MustCompile(`(\w+)="([^"]*)"`)

/* do sends req, and once more with a bearer token if the registry asks
 * for one; *token keeps it for the next request. */
func (r Registry) do(ctx context.Context, req *http.Request, token *string) (*http.Response, error) {
	if *token != "" {
		req.Header.Set("Authorization", "Bearer "+*token)
	}
	resp, err := r.client().Do(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || *token != "" {
		return resp, err
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	resp.Body.Close()
	if !strings.HasPrefix(strings.ToLower(challenge), "bearer ") {
		return nil, errors.New("the registry asked for a sign-in panel can't give")
	}
	params := map[string]string{}
	for _, m := range challengeRE.FindAllStringSubmatch(challenge, -1) {
		params[strings.ToLower(m[1])] = m[2]
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Host == "" {
		return nil, errors.New("the registry's sign-in is not one panel understands")
	}
	q := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if params[k] != "" {
			q.Set(k, params[k])
		}
	}
	realm.RawQuery = q.Encode()
	treq, _ := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	tresp, err := r.client().Do(treq)
	if err != nil {
		return nil, err
	}
	defer tresp.Body.Close()
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if tresp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(tresp.Body, 1<<20)).Decode(&tok) != nil {
		return nil, fmt.Errorf("the registry's sign-in said %s", tresp.Status)
	}
	*token = tok.Token
	if *token == "" {
		*token = tok.AccessToken
	}
	again := req.Clone(ctx)
	again.Header.Set("Authorization", "Bearer "+*token)
	return r.client().Do(again)
}

var nextRE = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)

// Tags is every tag of the image's repository, a page at a time.
func (r Registry) Tags(ctx context.Context, image string) ([]string, error) {
	base, repo, err := r.splitImage(image)
	if err != nil {
		return nil, err
	}
	token := ""
	next := base + "/v2/" + repo + "/tags/list?n=1000"
	var out []string
	for page := 0; next != "" && page < 50; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		resp, err := r.do(ctx, req, &token)
		if err != nil {
			return nil, err
		}
		var got struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&got)
		link := resp.Header.Get("Link")
		status := resp.Status
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the registry said %s", status)
		}
		if err != nil {
			return nil, fmt.Errorf("the registry's list of tags: %w", err)
		}
		out = append(out, got.Tags...)
		next = ""
		if m := nextRE.FindStringSubmatch(link); m != nil {
			u, err := url.Parse(m[1])
			if err == nil {
				b, _ := url.Parse(base)
				next = b.ResolveReference(u).String()
			}
		}
	}
	return out, nil
}

// manifestTypes are what a digest is asked for: the index first, which is what a recipe pins.
const manifestTypes = "application/vnd.oci.image.index.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, " +
	"application/vnd.docker.distribution.manifest.v2+json"

// Digest is the digest a tag names now.
func (r Registry) Digest(ctx context.Context, image, tag string) (string, error) {
	base, repo, err := r.splitImage(image)
	if err != nil {
		return "", err
	}
	token := ""
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, base+"/v2/"+repo+"/manifests/"+url.PathEscape(tag), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Accept", manifestTypes)
		resp, err := r.do(ctx, req, &token)
		if err != nil {
			return "", err
		}
		d := resp.Header.Get("Docker-Content-Digest")
		var body []byte
		if method == http.MethodGet {
			body, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("the registry said %s for %s", resp.Status, tag)
		}
		if ValidDigest(d) {
			return d, nil
		}
		if method == http.MethodGet && len(body) > 0 {
			sum := sha256.Sum256(body)
			return "sha256:" + hex.EncodeToString(sum[:]), nil
		}
	}
	return "", fmt.Errorf("the registry gave no digest for %s", tag)
}

// Newer is a newer image of an app: its tag, as the page says it, and its digest.
type Newer struct {
	Tag     string `json:"tag"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

/* Latest is the newest small update of an app installed at version
 * `from`, digest `have`: the highest version tag with the same major and
 * minor version, and newer -- unless it is the very image installed, as
 * Plex's own version tag is for the release the recipe pins. ok is false
 * when there is none. */
func (r Registry) Latest(ctx context.Context, image, from, have string) (Newer, bool, error) {
	tags, err := r.Tags(ctx, image)
	if err != nil {
		return Newer{}, false, err
	}
	best := ""
	for _, t := range tags {
		if !SmallUpdate(from, t) {
			continue
		}
		if best == "" || CompareVersions(t, best) > 0 {
			best = t
		}
	}
	if best == "" {
		return Newer{}, false, nil
	}
	d, err := r.Digest(ctx, image, best)
	if err != nil {
		return Newer{}, false, err
	}
	if d == have {
		return Newer{}, false, nil
	}
	return Newer{Tag: best, Version: ShownVersion(best), Digest: d}, true, nil
}
