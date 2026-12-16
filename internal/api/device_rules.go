package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"panel/internal/httpx"
	"panel/internal/pausesched"
	"panel/internal/store"
)

/* A device that does not follow its person's rules (1.216.0; the
 * operator, 29 November 2026: "I haven't add the time schedule to the
 * phone, as I don't want that to activate, as it would just switch to
 * 5G"; the "Panel app: a new start" canvas, screens 2, 3 and 6). One
 * switch per device: off, it is still its person's -- listed under them,
 * counted for who is home -- but their bedtime, their daily time (nor
 * counted in it) and their pause leave it alone. Its own schedule, its
 * own pause, still hold. The first time a phone is given to somebody,
 * whoever gave it is asked whether it has mobile data; each household
 * answers for itself. And when it is left out, it can be put in once:
 * pausing the person, "also" it; their bedtime, "the phone too, tonight"
 * (schedule-except kind also). */

// freeDevices is every device free of its person's rules; unreadable, none (all limited, as before).
func (s *Server) freeDevices(ctx context.Context) map[string]bool {
	rules, err := s.cfg.Store.DeviceRules(ctx)
	if err != nil {
		s.cfg.Logger.Printf("device rules: %v", err)
		return map[string]bool{}
	}
	out := map[string]bool{}
	for mac, free := range rules {
		if free {
			out[mac] = true
		}
	}
	return out
}

/* ruledOwners is whose each device is, for a person's rules: every device
 * given to somebody, less those free of their rules. */
func (s *Server) ruledOwners(ctx context.Context) (map[string]int64, error) {
	owners, err := s.cfg.Store.DeviceOwners(ctx)
	if err != nil {
		return nil, err
	}
	free := s.freeDevices(ctx)
	out := make(map[string]int64, len(owners))
	for mac, id := range owners {
		if !free[mac] {
			out[mac] = id
		}
	}
	return out, nil
}

var phoneWords = regexp.MustCompile(`(?i)\b(i?phone|android|galaxy|pixel|oneplus|xiaomi|redmi|oppo|motorola|moto g|nokia|huawei)\b`)

/* looksLikePhone says a device is probably a phone: given the kind, or so
 * named by itself or by the network's guess ("iPhone", "Galaxy-S23"). A
 * tablet is not asked about: few have mobile data. */
func looksLikePhone(kind, label string) bool {
	if kind != "" {
		return kind == "phone"
	}
	return phoneWords.MatchString(strings.NewReplacer("-", " ", "_", " ").Replace(label))
}

/* askMobile says whether to ask about a device just given to a person:
 * a phone nobody has answered for yet. */
func (s *Server) askMobile(ctx context.Context, mac string) bool {
	rules, err := s.cfg.Store.DeviceRules(ctx)
	if err != nil {
		return false
	}
	if _, answered := rules[mac]; answered {
		return false
	}
	return looksLikePhone(s.givenLabels(ctx)[mac].Kind, s.deviceLabels(ctx)[mac])
}

/* householdDeviceRules is POST /api/household/device-rules {mac, free}:
 * the switch, or the answer to the phone's question. By whoever may change
 * the person's schedule -- not the child themself. */
func (s *Server) householdDeviceRules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	var req struct {
		MAC  string `json:"mac"`
		Free bool   `json:"free"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		refuse("Say which device, and whether it follows the rules.")
		return
	}
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	if !s.mayEditSchedule(ctx, u, owners[mac], mac) {
		refuse("Only somebody else in the household can change whether your devices follow your rules.")
		return
	}
	if err := s.cfg.Store.SetDeviceFree(ctx, mac, req.Free, u.Username); err != nil {
		refuse(err.Error())
		return
	}
	label := s.deviceLabels(ctx)[mac]
	if label == "" {
		label = "a device"
	}
	detail, moment := "follows its person's rules", upFirst(label)+" follows the rules again"
	if req.Free {
		detail, moment = "not limited", upFirst(label)+" isn't limited any more"
	}
	s.hhAudit(r, "core.household.device-rules", mac, detail, true, moment)
	// Paused by its person's rules now, it is let go; limited again, paused with them.
	s.rulesTick(ctx)
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* householdDeviceRoom is POST /api/household/device-room {mac, room}: a
 * heading on the devices list for a device nobody owns. */
func (s *Server) householdDeviceRoom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	var req struct {
		MAC  string `json:"mac"`
		Room string `json:"room"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		refuse("Say which device, and which room.")
		return
	}
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	if !s.sortsDevices(ctx, u) {
		refuse("Somebody without a bedtime or daily time of their own puts devices in rooms.")
		return
	}
	if err := s.cfg.Store.SetDeviceRoom(ctx, mac, req.Room, u.Username); err != nil {
		refuse(err.Error())
		return
	}
	// In a room, sorted: no longer new (placed at home, unless placed already).
	if places, err := s.cfg.Store.DevicePlaces(ctx); err == nil && strings.TrimSpace(req.Room) != "" {
		if _, placed := places[mac]; !placed {
			s.cfg.Store.SetDevicePlaces(ctx, []string{mac}, "home", u.Username, time.Now())
		}
	}
	// In a room, it is nobody's: the house's (its pause, if its person's, let go with them).
	if owners, _ := s.cfg.Store.DeviceOwners(ctx); strings.TrimSpace(req.Room) != "" && owners[mac] != 0 {
		s.cfg.Store.SetDeviceOwner(ctx, mac, 0)
		s.deviceGiven(r, mac, owners[mac], 0)
	}
	s.hhAudit(r, "core.household.device-room", mac, req.Room, true, "")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* mergeable is the schedule a person's devices share, when one or more of
 * theirs have one and every one that has, the same times: what they had
 * to do before a device could be left out of a person's rules (the
 * operator made one per device, the phone without). */
func mergeable(scheds map[string]pausesched.Schedule, owners map[string]int64, person int64) (pausesched.Schedule, bool) {
	var first *pausesched.Schedule
	for mac, id := range owners {
		if id != person {
			continue
		}
		sc, ok := scheds[scheduleKey(0, mac)]
		if !ok {
			continue
		}
		if first == nil {
			c := sc
			first = &c
		} else if !reflect.DeepEqual(sc.School, first.School) || !reflect.DeepEqual(sc.Weekend, first.Weekend) {
			return pausesched.Schedule{}, false
		}
	}
	if first == nil {
		return pausesched.Schedule{}, false
	}
	return *first, true
}

/* householdScheduleMerge is POST /api/household/schedule-merge {person}:
 * the devices' shared schedule made the person's, the devices' own taken
 * away, and each of their devices that had none left free of it -- as
 * the operator had it, the phone not paused. Once. */
func (s *Server) householdScheduleMerge(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	var req struct {
		Person int64 `json:"person"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Person == 0 {
		refuse("Say whose bedtime.")
		return
	}
	label, problem := s.scheduleTarget(ctx, req.Person, "")
	if problem != "" {
		refuse(problem)
		return
	}
	if !s.mayEditSchedule(ctx, u, req.Person, "") {
		refuse("Only somebody else in the household can change your bedtime.")
		return
	}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	unlock := s.lockRules()
	scheds, err := s.loadSchedules(ctx)
	if err != nil {
		unlock()
		refuse("The schedules could not be read: " + err.Error())
		return
	}
	if _, own := scheds[scheduleKey(req.Person, "")]; own {
		unlock()
		refuse(upFirst(label) + " has a bedtime already.")
		return
	}
	sc, ok := mergeable(scheds, owners, req.Person)
	if !ok {
		unlock()
		refuse(upFirst(label) + "'s devices don't share one schedule.")
		return
	}
	sc.By, sc.At = u.Username, s.now().Unix()
	scheds[scheduleKey(req.Person, "")] = sc
	var leftOut []string
	for mac, id := range owners {
		if id != req.Person {
			continue
		}
		if _, had := scheds[scheduleKey(0, mac)]; had {
			delete(scheds, scheduleKey(0, mac))
		} else {
			leftOut = append(leftOut, mac)
		}
	}
	err = s.saveSchedules(ctx, scheds)
	unlock()
	if err != nil {
		refuse("The schedules could not be kept: " + err.Error())
		return
	}
	for _, mac := range leftOut {
		s.cfg.Store.SetDeviceFree(ctx, mac, true, u.Username)
	}
	s.hhAudit(r, "core.household.schedule-merge", "person", label, true, "One bedtime for "+label)
	s.rulesTick(ctx)
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "left_out": len(leftOut)})
}

/* sortsDevices says who may say whose a device is, name it, or put it in
 * a room, from the household page or the app (1.216.1): an administrator,
 * or a grown-up of the house -- whoever answers the asks for more time,
 * having no bedtime or daily time of their own. A grown-up may well sign
 * in with the household account rather than one of their own. */
func (s *Server) sortsDevices(ctx context.Context, u *store.User) bool {
	if u == nil {
		return false
	}
	return httpx.Grants(ctx).Can("core.user.write") || s.answersAsks(ctx, *u)
}

/* householdDeviceGive is POST /api/household/device-give {mac, person}:
 * whose a device is (0, the house's), as /api/device-owner does for an
 * administrator; answered as it is, with ask_mobile for a phone. */
func (s *Server) householdDeviceGive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	var req struct {
		MAC    string `json:"mac"`
		Person int64  `json:"person"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		refuse("Say which device, and whose.")
		return
	}
	if !s.sortsDevices(ctx, u) {
		refuse("Somebody without a bedtime or daily time of their own says whose a device is.")
		return
	}
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	before, _ := s.cfg.Store.DeviceOwners(ctx)
	if err := s.cfg.Store.SetDeviceOwner(ctx, mac, req.Person); err != nil {
		refuse(err.Error())
		return
	}
	s.deviceGiven(r, mac, before[mac], req.Person)
	/* Somebody's, or the house's on purpose: sorted, no longer new -- placed
	 * at home as the Network page would, unless it is placed already. */
	if places, err := s.cfg.Store.DevicePlaces(ctx); err == nil {
		if _, placed := places[mac]; !placed {
			s.cfg.Store.SetDevicePlaces(ctx, []string{mac}, "home", u.Username, time.Now())
		}
	}
	out := map[string]any{"ok": true}
	if req.Person != 0 {
		s.cfg.Store.SetDeviceRoom(ctx, mac, "", "")
		if before[mac] != req.Person && s.askMobile(ctx, mac) {
			out["ask_mobile"] = true
		}
	}
	s.hhAudit(r, "core.people.device", mac, "person "+strconv.FormatInt(req.Person, 10), true, "")
	httpx.JSON(w, http.StatusOK, out)
}

// householdDeviceName is POST /api/household/device-name {mac, name}: "" gives it its own name back; its kind is kept.
func (s *Server) householdDeviceName(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	var req struct {
		MAC  string `json:"mac"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		refuse("Say which device, and its name.")
		return
	}
	if !s.sortsDevices(ctx, u) {
		refuse("Somebody without a bedtime or daily time of their own names devices.")
		return
	}
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	kind := s.givenLabels(ctx)[mac].Kind
	if err := s.cfg.Store.SetDeviceLabel(ctx, mac, req.Name, kind, u.Username, time.Now()); err != nil {
		refuse(err.Error())
		return
	}
	s.hhAudit(r, "core.device.label", mac, strings.TrimSpace(req.Name), true, "")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}
