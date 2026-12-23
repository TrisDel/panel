/* Package purpose guesses what a connection is for (1.156.0; design/
 * appliances.md, decisions 252-253 and 265): "Watching Netflix",
 * "Updating Windows", "a VPN, probably", from what the panel knows of its
 * far end -- the name a device asked for it, who owns the address, and the
 * port -- and says what the guess rests on.
 *
 * A guess, and said as one. The tables are short on purpose: the
 * services a household uses most, by the names and owners they use. What
 * matches nothing but has a name is browsing, named by its site; what has
 * no name and no known owner is "not recognised" -- the one kind the page
 * draws in amber, because a device reaching an address it never looked up
 * is worth a look (a VPN, a game's server, or something it should not be
 * doing). */
package purpose

import (
	"strconv"
	"strings"
)

// The groups the page shows connections under, in its order.
const (
	Video    = "video"
	Music    = "music"
	Games    = "games"
	Calls    = "calls"
	Mail     = "mail"
	Social   = "social"
	Backup   = "backup"
	Browsing = "browsing"
	VPN      = "vpn"
	System   = "system"
	Outside  = "outside"
	Unknown  = "unknown"
	/* 1.209.0 (decisions 428-430): the operator's "media" was "Watching
	 * Plex" for a call to scrobbles.plex.tv -- Plex being told what was
	 * played -- and "Not recognised" for Quad9. */
	Reports = "reports" // telling a maker what you do: telemetry, play reports, viewing trackers
	Ads     = "ads"     // ad and tracking networks
	Home    = "home"    // smart-home devices and their makers' clouds
	Around  = "around"  // a public DNS service asked directly, past the panel's DNS
	/* 1.230.0, with the open domain list: what devices and apps do by
	 * themselves (a phone on its maker's cloud), and banks and shops. */
	Background = "background"
	Shopping   = "shopping"
)

// Groups are the groups in the page's order, with their headings.
var Groups = []struct{ ID, Title string }{
	{Unknown, "Not recognised"},
	{Around, "Around panel's DNS"},
	{Outside, "From outside"},
	{Reports, "Reporting to the maker"},
	{Ads, "Ads and tracking"},
	{Video, "Video"},
	{Music, "Music"},
	{Games, "Games"},
	{Calls, "Messages and calls"},
	{Mail, "E-mail"},
	{Social, "Social"},
	{Shopping, "Banking and shopping"},
	{Home, "Smart home"},
	{Backup, "Backups and updates"},
	{VPN, "VPN"},
	{Background, "Background"},
	{Browsing, "Browsing and apps"},
	{System, "The house's own workings"},
}

// In is what is known of a connection.
type In struct {
	Name  string // the name a device asked for the far end, if one did
	Owner string // who owns the address (the owner list's description)
	Proto string // "tcp", "udp"
	Port  uint16 // the far end's port
	Dir   string // "out", "in", "self"
	Local uint16 // the house's port, for one in from outside
	Addr  string // the far end's address (1.209.0: a public DNS service is known by it)
}

// Guess is what it is probably for.
type Guess struct {
	Group   string `json:"group"`
	Service string `json:"service"` // "Netflix", "github.com", "WireGuard"
	// Doing is the phrase a row reads: "Watching Netflix", "Browsing github.com".
	Doing string `json:"doing"`
	// Basis is why, in a sentence.
	Basis string `json:"basis"`
	// Known: by its name or its owner. Not known is "not recognised".
	Known bool `json:"known"`
	// About is what the service is, a sentence; Block what blocking it does (1.209.0).
	About string `json:"about,omitempty"`
	Block string `json:"block,omitempty"`
}

type service struct {
	group, name, doing string
}

// note is what a service is, and what blocking it does: by the byName key (1.209.0).
type note struct{ about, block string }

/* byName: the last labels of a name, longest first wins. Each a service a
 * household uses, by the names its apps and players actually ask for. */
var byName = map[string]service{
	// Video.
	"netflix.com": {Video, "Netflix", "Watching Netflix"}, "nflxvideo.net": {Video, "Netflix", "Watching Netflix"},
	"nflxso.net": {Video, "Netflix", "Watching Netflix"}, "nflxext.com": {Video, "Netflix", "Watching Netflix"},
	"youtube.com": {Video, "YouTube", "Watching YouTube"}, "googlevideo.com": {Video, "YouTube", "Watching YouTube"},
	"ytimg.com": {Video, "YouTube", "Watching YouTube"}, "youtubei.googleapis.com": {Video, "YouTube", "Watching YouTube"},
	"disneyplus.com": {Video, "Disney+", "Watching Disney+"}, "dssott.com": {Video, "Disney+", "Watching Disney+"},
	"bamgrid.com": {Video, "Disney+", "Watching Disney+"}, "primevideo.com": {Video, "Prime Video", "Watching Prime Video"},
	"aiv-cdn.net": {Video, "Prime Video", "Watching Prime Video"}, "aiv-delivery.net": {Video, "Prime Video", "Watching Prime Video"},
	"twitch.tv": {Video, "Twitch", "Watching Twitch"}, "ttvnw.net": {Video, "Twitch", "Watching Twitch"},
	"videoland.com": {Video, "Videoland", "Watching Videoland"}, "npo.nl": {Video, "NPO", "Watching NPO"},
	"npostart.nl": {Video, "NPO", "Watching NPO"}, "max.com": {Video, "Max", "Watching Max"},
	"hbomax.com": {Video, "Max", "Watching Max"}, "skyshowtime.com": {Video, "SkyShowtime", "Watching SkyShowtime"},
	"tv.apple.com": {Video, "Apple TV", "Watching Apple TV"},
	"vimeo.com":    {Video, "Vimeo", "Watching Vimeo"}, "vimeocdn.com": {Video, "Vimeo", "Watching Vimeo"},
	/* Plex (1.209.0), by what each part does: only a server's stream and
	 * Plex's own films and TV are watching. */
	"plex.direct":               {Video, "Plex", "Watching Plex (from a Plex server)"},
	"vod.provider.plex.tv":      {Video, "Plex", "Watching Plex's free films and shows"},
	"epg.provider.plex.tv":      {Video, "Plex", "Watching Plex's live TV"},
	"scrobbles.plex.tv":         {Reports, "Plex", "Telling Plex what was played"},
	"analytics.plex.tv":         {Reports, "Plex", "Sending Plex usage statistics"},
	"metrics.plex.tv":           {Reports, "Plex", "Sending Plex playback statistics"},
	"metadata.provider.plex.tv": {Browsing, "Plex", "Fetching posters and descriptions for Plex"},
	"metadata-static.plex.tv":   {Browsing, "Plex", "Fetching posters and descriptions for Plex"},
	"images.plex.tv":            {Browsing, "Plex", "Fetching posters and descriptions for Plex"},
	"discover.provider.plex.tv": {Video, "Plex", "Browsing Plex's Discover"},
	"pubsub.plex.tv":            {Browsing, "Plex", "Plex's notifications"},
	"plex.bz":                   {Browsing, "Plex", "Plex's notifications"},
	"plex.tv":                   {Browsing, "Plex", "Plex: account and finding servers"},
	// Music.
	"spotify.com": {Music, "Spotify", "Listening to Spotify"}, "scdn.co": {Music, "Spotify", "Listening to Spotify"},
	"spotifycdn.com": {Music, "Spotify", "Listening to Spotify"}, "deezer.com": {Music, "Deezer", "Listening to Deezer"},
	"music.apple.com": {Music, "Apple Music", "Listening to Apple Music"}, "tidal.com": {Music, "Tidal", "Listening to Tidal"},
	"soundcloud.com": {Music, "SoundCloud", "Listening to SoundCloud"}, "sonos.com": {Music, "Sonos", "Sonos"},
	// Games.
	"playstation.net": {Games, "PlayStation Network", "PlayStation"}, "playstation.com": {Games, "PlayStation Network", "PlayStation"},
	"sonyentertainmentnetwork.com": {Games, "PlayStation Network", "PlayStation"},
	"xboxlive.com":                 {Games, "Xbox network", "Xbox"}, "xbox.com": {Games, "Xbox network", "Xbox"},
	"steampowered.com": {Games, "Steam", "Steam"}, "steamcontent.com": {Games, "Steam", "Steam"},
	"steamserver.net": {Games, "Steam", "Steam"}, "steamstatic.com": {Games, "Steam", "Steam"}, "valve.net": {Games, "Steam", "Steam"},
	"epicgames.com": {Games, "Epic Games", "Epic Games"}, "epicgames.dev": {Games, "Epic Games", "Epic Games"},
	"nintendo.net": {Games, "Nintendo", "Nintendo"}, "nintendo.com": {Games, "Nintendo", "Nintendo"},
	"riotgames.com": {Games, "Riot Games", "Riot Games"}, "battle.net": {Games, "Battle.net", "Battle.net"},
	"blizzard.com": {Games, "Battle.net", "Battle.net"}, "ea.com": {Games, "EA", "EA"},
	"roblox.com": {Games, "Roblox", "Roblox"}, "rbxcdn.com": {Games, "Roblox", "Roblox"},
	"minecraft.net": {Games, "Minecraft", "Minecraft"}, "mojang.com": {Games, "Minecraft", "Minecraft"},
	"fortnite.com": {Games, "Fortnite", "Fortnite"},
	/* 1.230.0: games the operator's house plays that panel didn't know --
	 * Rust, its maker and the community servers people play it on. */
	"playrust.com": {Games, "Rust", "Playing Rust"}, "facepunch.com": {Games, "Rust", "Playing Rust"},
	"rustopia.gg": {Games, "Rust", "Playing Rust (Rustopia)"}, "rustoria.uk": {Games, "Rust", "Playing Rust (Rustoria)"},
	"rustoria.co": {Games, "Rust", "Playing Rust (Rustoria)"}, "atlasrust.uk": {Games, "Rust", "Playing Rust (Atlas)"},
	"moose.gg":  {Games, "Rust", "Playing Rust (Moose)"},
	"psynet.gg": {Games, "Rocket League", "Playing Rocket League"}, "rocketleague.com": {Games, "Rocket League", "Playing Rocket League"},
	"eascdn.net": {Games, "EA", "EA"}, "medal.tv": {Games, "Medal", "Sharing game clips (Medal)"},
	// Messages and calls.
	"whatsapp.net": {Calls, "WhatsApp", "WhatsApp"}, "whatsapp.com": {Calls, "WhatsApp", "WhatsApp"},
	"signal.org": {Calls, "Signal", "Signal"}, "telegram.org": {Calls, "Telegram", "Telegram"},
	"zoom.us": {Calls, "Zoom", "Zoom"}, "teams.microsoft.com": {Calls, "Teams", "Teams"},
	"skype.com": {Calls, "Skype", "Skype"}, "discord.com": {Calls, "Discord", "Discord"},
	"discord.gg": {Calls, "Discord", "Discord"}, "discordapp.com": {Calls, "Discord", "Discord"},
	"discord.media": {Calls, "Discord", "Discord"}, "push.apple.com": {Calls, "Apple notifications", "Apple notifications"},
	"facetime.apple.com": {Calls, "FaceTime", "FaceTime"}, "meet.google.com": {Calls, "Google Meet", "Google Meet"},
	"slack.com": {Calls, "Slack", "Slack"},
	// Social.
	"facebook.com": {Social, "Facebook", "Facebook"}, "fbcdn.net": {Social, "Facebook", "Facebook"},
	"instagram.com": {Social, "Instagram", "Instagram"}, "cdninstagram.com": {Social, "Instagram", "Instagram"},
	"tiktok.com": {Social, "TikTok", "TikTok"}, "tiktokcdn.com": {Social, "TikTok", "TikTok"},
	"tiktokv.com": {Social, "TikTok", "TikTok"}, "snapchat.com": {Social, "Snapchat", "Snapchat"},
	"x.com": {Social, "X", "X"}, "twitter.com": {Social, "X", "X"}, "twimg.com": {Social, "X", "X"},
	"reddit.com": {Social, "Reddit", "Reddit"}, "redd.it": {Social, "Reddit", "Reddit"},
	"pinterest.com": {Social, "Pinterest", "Pinterest"}, "linkedin.com": {Social, "LinkedIn", "LinkedIn"},
	// Backups and updates.
	"icloud.com": {Backup, "iCloud", "iCloud"}, "icloud-content.com": {Backup, "iCloud", "Backing up to iCloud"},
	"windowsupdate.com":         {Backup, "Windows Update", "Updating Windows"},
	"update.microsoft.com":      {Backup, "Windows Update", "Updating Windows"},
	"delivery.mp.microsoft.com": {Backup, "Windows Update", "Updating Windows"},
	"swcdn.apple.com":           {Backup, "Apple software update", "Updating Apple software"},
	"mesu.apple.com":            {Backup, "Apple software update", "Updating Apple software"},
	"updates.cdn-apple.com":     {Backup, "Apple software update", "Updating Apple software"},
	"debian.org":                {Backup, "Debian", "Updating Debian"}, "ubuntu.com": {Backup, "Ubuntu", "Updating Ubuntu"},
	"dropbox.com": {Backup, "Dropbox", "Dropbox"}, "dropboxapi.com": {Backup, "Dropbox", "Dropbox"},
	"onedrive.com": {Backup, "OneDrive", "OneDrive"}, "onedrive.live.com": {Backup, "OneDrive", "OneDrive"},
	"drive.google.com": {Backup, "Google Drive", "Google Drive"}, "photos.google.com": {Backup, "Google Photos", "Google Photos"},
	"backblazeb2.com":     {Backup, "Backblaze", "Backing up to Backblaze"},
	"play.googleapis.com": {Backup, "Google Play", "Updating apps"},
	/* Reporting to the maker (1.209.0): diagnostic data, crash reports,
	 * viewing trackers, app analytics. Names from the makers' own lists
	 * where they publish them (Microsoft's "configure Windows diagnostic
	 * data"), else the ones privacy lists and researchers name. */
	"events.data.microsoft.com":         {Reports, "Microsoft", "Sending Windows diagnostic data"},
	"vortex-win.data.microsoft.com":     {Reports, "Microsoft", "Sending Windows diagnostic data"},
	"settings-win.data.microsoft.com":   {Reports, "Microsoft", "Windows diagnostic data settings"},
	"watson.telemetry.microsoft.com":    {Reports, "Microsoft", "Sending Windows error reports"},
	"telemetry.microsoft.com":           {Reports, "Microsoft", "Sending Windows diagnostic data"},
	"samsungacr.com":                    {Reports, "Samsung TV", "Telling Samsung what's on the TV (ACR)"},
	"acr-eu-prd.samsungcloud.tv":        {Reports, "Samsung TV", "Telling Samsung what's on the TV (ACR)"},
	"acr0.samsungcloudsolution.com":     {Reports, "Samsung TV", "Telling Samsung what's on the TV (ACR)"},
	"alphonso.tv":                       {Reports, "LG TV", "Telling LG's partner what's on the TV (ACR)"},
	"logs.roku.com":                     {Reports, "Roku", "Sending Roku usage logs"},
	"metrics.icloud.com":                {Reports, "Apple", "Sending Apple usage statistics"},
	"device-metrics-us.amazon.com":      {Reports, "Amazon", "Sending Amazon device statistics"},
	"app-measurement.com":               {Reports, "Google Firebase", "Sending an app's usage statistics"},
	"firebaselogging-pa.googleapis.com": {Reports, "Google Firebase", "Sending an app's usage statistics"},
	"crashlytics.com":                   {Reports, "Google Firebase", "Sending an app's crash reports"},
	// Ads and tracking (1.209.0).
	"doubleclick.net":       {Ads, "Google", "Ads (Google)"},
	"googlesyndication.com": {Ads, "Google", "Ads (Google)"},
	"googleadservices.com":  {Ads, "Google", "Ads (Google)"},
	"google-analytics.com":  {Ads, "Google", "Tracking visits (Google Analytics)"},
	"amazon-adsystem.com":   {Ads, "Amazon", "Ads (Amazon)"},
	"adnxs.com":             {Ads, "Xandr", "Ads (Xandr)"},
	"criteo.com":            {Ads, "Criteo", "Ads (Criteo)"},
	"adsrvr.org":            {Ads, "The Trade Desk", "Ads (The Trade Desk)"},
	"scorecardresearch.com": {Ads, "Comscore", "Tracking visits (Comscore)"},
	"taboola.com":           {Ads, "Taboola", "Ads (Taboola)"},
	"outbrain.com":          {Ads, "Outbrain", "Ads (Outbrain)"},
	// Smart home (1.209.0): devices that talk to their maker's cloud.
	"tuya.com":        {Home, "Tuya", "A smart-home device (Tuya, Smart Life)"},
	"tuyaeu.com":      {Home, "Tuya", "A smart-home device (Tuya, Smart Life)"},
	"tuyaus.com":      {Home, "Tuya", "A smart-home device (Tuya, Smart Life)"},
	"meethue.com":     {Home, "Philips Hue", "Philips Hue"},
	"ring.com":        {Home, "Ring", "Ring"},
	"nest.com":        {Home, "Google Nest", "Google Nest"},
	"coolkit.cc":      {Home, "eWeLink", "A smart-home device (eWeLink)"},
	"shelly.cloud":    {Home, "Shelly", "Shelly"},
	"smartthings.com": {Home, "SmartThings", "SmartThings"},
	"tplinkcloud.com": {Home, "TP-Link", "A smart-home device (TP-Link Kasa, Tapo)"},
	// School (1.230.0).
	"edupage.org": {Browsing, "EduPage", "School (EduPage)"},
	// VPN services (1.230.0), by their apps' names; a tunnel itself is known by its port.
	"mullvad.net": {VPN, "Mullvad", "VPN (Mullvad)"},
	// The house's own workings.
	"home.arpa": {System, "This home", "This home's own names"},
	"ntp.org":   {System, "Time", "Keeping time"}, "time.apple.com": {System, "Time", "Keeping time"},
	"time.windows.com": {System, "Time", "Keeping time"}, "time.google.com": {System, "Time", "Keeping time"},
	"connectivitycheck.gstatic.com": {System, "Connection check", "Checking the connection"},
	"captive.apple.com":             {System, "Connection check", "Checking the connection"},
	"msftconnecttest.com":           {System, "Connection check", "Checking the connection"},
}

/* notes: what a service is and what blocking it does, by its byName key
 * (1.209.0, decision 430): "Block it for ..." with its consequence, not
 * only its reach. */
var notes = map[string]note{
	"plex.direct": {"A Plex server sending video or music, usually your own from outside the house, or a friend's.",
		"Plex can't stream from that server."},
	"vod.provider.plex.tv": {"Plex's own free films and shows.", "Plex's free films and shows stop; your own library keeps working."},
	"epg.provider.plex.tv": {"Plex's live TV and its guide.", "Plex's live TV stops; your own library keeps working."},
	"scrobbles.plex.tv": {"Plex keeps your watch history in step: what was played, how far, and your ratings, reported to Plex.",
		"Plex keeps playing, but \u201cwatched\u201d marks, continue watching and ratings stop syncing between your devices."},
	"analytics.plex.tv": {"Statistics about how Plex is used, sent to Plex.", "Nothing you use stops."},
	"metrics.plex.tv":   {"Statistics about what Plex played and how well, sent to Plex.", "Nothing you use stops."},
	"metadata.provider.plex.tv": {"Posters, descriptions and cast for the films and shows in your library.",
		"New things in your library come without posters or descriptions."},
	"metadata-static.plex.tv": {"Posters, descriptions and cast for the films and shows in your library.",
		"New things in your library come without posters or descriptions."},
	"images.plex.tv":            {"Pictures for Plex's pages.", "Some of Plex's pictures stay empty."},
	"discover.provider.plex.tv": {"Plex's Discover: what's on other services, and friends' activity.", "Discover stops; your own library keeps working."},
	"pubsub.plex.tv":            {"How Plex tells an app that something changed.", "Plex apps notice changes later, or only when reopened."},
	"plex.bz":                   {"How Plex tells an app that something changed.", "Plex apps notice changes later, or only when reopened."},
	"plex.tv": {"Plex's account service: signing in, and finding your servers.",
		"Plex apps can't sign in or find your server from outside; at home, playing may still work."},
	"events.data.microsoft.com": {"Windows' diagnostic data: how the computer and its apps are used and how they behave, sent to Microsoft.",
		"Windows keeps working; Microsoft stops getting its diagnostic data."},
	"vortex-win.data.microsoft.com":   {"Windows' diagnostic data, sent to Microsoft.", "Windows keeps working; Microsoft stops getting its diagnostic data."},
	"settings-win.data.microsoft.com": {"What Windows should report, as Microsoft sets it.", "Windows keeps working."},
	"watson.telemetry.microsoft.com":  {"Crash reports from Windows and its apps, sent to Microsoft.", "Windows keeps working; crashes aren't reported."},
	"telemetry.microsoft.com":         {"Windows' diagnostic data, sent to Microsoft.", "Windows keeps working; Microsoft stops getting its diagnostic data."},
	"samsungacr.com": {"Automatic content recognition: the TV recognises what's on screen, from any input, and reports it for advertising.",
		"The TV keeps working; it stops reporting what you watch. You can also switch it off in the TV's privacy settings (Viewing Information Services)."},
	"acr-eu-prd.samsungcloud.tv": {"Automatic content recognition: the TV recognises what's on screen and reports it for advertising.",
		"The TV keeps working; it stops reporting what you watch."},
	"acr0.samsungcloudsolution.com": {"Automatic content recognition: the TV recognises what's on screen and reports it for advertising.",
		"The TV keeps working; it stops reporting what you watch."},
	"alphonso.tv": {"Automatic content recognition for LG TVs: what's on screen, reported for advertising.",
		"The TV keeps working; it stops reporting what you watch. LG calls the setting Live Plus."},
	"logs.roku.com": {"Usage logs from a Roku device, sent to Roku.", "The Roku keeps working."},
	"metrics.icloud.com": {"Statistics about how an Apple device and iCloud are used, sent to Apple. The device's Settings, Privacy, Analytics says what is shared.",
		"The device and iCloud keep working; Apple gets less."},
	"device-metrics-us.amazon.com":      {"Usage statistics from an Amazon device (Fire TV, Echo, Kindle), sent to Amazon.", "The device keeps working."},
	"app-measurement.com":               {"Google's analytics for apps: how an app is used, sent to its maker through Google.", "Apps keep working; their makers lose the statistics."},
	"firebaselogging-pa.googleapis.com": {"Google's analytics for apps, sent to their makers through Google.", "Apps keep working; their makers lose the statistics."},
	"crashlytics.com":                   {"Crash reports from apps, sent to their makers through Google.", "Apps keep working; crashes aren't reported."},
	"doubleclick.net":                   {"Google's advertising network.", "Some ads don't show; a few sites or apps may miss a part."},
	"googlesyndication.com":             {"Google's advertising network.", "Some ads don't show; a few sites may miss a part."},
	"googleadservices.com":              {"Google's advertising network: what an ad led to.", "Some ads don't show; a sponsored search result may not open."},
	"google-analytics.com":              {"Google Analytics: which pages a visitor sees, for the site's owner.", "Sites keep working."},
	"amazon-adsystem.com":               {"Amazon's advertising network.", "Some ads don't show."},
	"tuya.com":                          {"Tuya's cloud, which Smart Life and many cheap smart plugs, bulbs and cameras need.", "The device stops answering its app, and often its schedules stop too."},
	"tuyaeu.com":                        {"Tuya's cloud, which Smart Life and many cheap smart plugs, bulbs and cameras need.", "The device stops answering its app, and often its schedules stop too."},
	"tuyaus.com":                        {"Tuya's cloud, which Smart Life and many cheap smart plugs, bulbs and cameras need.", "The device stops answering its app, and often its schedules stop too."},
	"meethue.com":                       {"Philips Hue's cloud: the app from outside, voice assistants, updates.", "The lights keep working at home; the app away from home and voice control stop."},
	"ring.com":                          {"Ring's cloud: doorbell and camera video, alerts.", "The doorbell or camera stops sending alerts and video."},
	"nest.com":                          {"Google Nest's cloud.", "The device stops working from its app."},
}

// groupNotes: a group's own words, for a service with none of its own.
var groupNotes = map[string]note{
	Reports: {"Information about how the device is used, sent to its maker.", "The device keeps working; its maker gets less."},
	Ads:     {"An advertising or tracking network.", "Some ads don't show; sites and apps keep working, now and then without a part."},
	Home:    {"A smart-home device talking to its maker's cloud.", "The device may stop answering its app, or stop altogether if it needs the cloud."},
	Background: {"A service a device or app uses by itself: its maker's cloud, sign-in, push messages, certificates.",
		"Parts of the device or app may stop working: sign-in, updates or notifications."},
	Shopping: {"A bank, shop or payment service.", "The site or app stops working on this device."},
}

/* publicDNS: the public DNS services, by address (1.209.0): a device
 * asking one directly asks past the panel's DNS -- and its ad blocking. */
var publicDNS = map[string]string{
	"9.9.9.9": "Quad9", "149.112.112.112": "Quad9", "9.9.9.10": "Quad9", "9.9.9.11": "Quad9",
	"2620:fe::fe": "Quad9", "2620:fe::9": "Quad9",
	"1.1.1.1": "Cloudflare DNS", "1.0.0.1": "Cloudflare DNS", "1.1.1.2": "Cloudflare DNS", "1.0.0.2": "Cloudflare DNS",
	"1.1.1.3": "Cloudflare DNS", "1.0.0.3": "Cloudflare DNS", "2606:4700:4700::1111": "Cloudflare DNS", "2606:4700:4700::1001": "Cloudflare DNS",
	"8.8.8.8": "Google DNS", "8.8.4.4": "Google DNS", "2001:4860:4860::8888": "Google DNS", "2001:4860:4860::8844": "Google DNS",
	"94.140.14.14": "AdGuard DNS", "94.140.15.15": "AdGuard DNS",
	"208.67.222.222": "OpenDNS", "208.67.220.220": "OpenDNS",
	"45.90.28.0": "NextDNS", "45.90.30.0": "NextDNS",
}

/* byOwner: owners whose addresses say the service by themselves, for a
 * connection no device looked up by name. Matched on the owner list's
 * description, upper case. Big clouds and delivery networks are known
 * (not amber) but say nothing of the purpose. */
var byOwner = []struct {
	match string
	svc   service
}{
	{"NETFLIX", service{Video, "Netflix", "Watching Netflix"}},
	{"SPOTIFY", service{Music, "Spotify", "Listening to Spotify"}},
	{"VALVE", service{Games, "Steam", "Steam"}},
	{"SONY INTERACTIVE", service{Games, "PlayStation Network", "PlayStation"}},
	{"RIOT", service{Games, "Riot Games", "Riot Games"}},
	{"BLIZZARD", service{Games, "Battle.net", "Battle.net"}},
	{"NINTENDO", service{Games, "Nintendo", "Nintendo"}},
	{"WHATSAPP", service{Calls, "WhatsApp", "WhatsApp"}},
	{"ZOOM", service{Calls, "Zoom", "Zoom"}},
	{"FACEBOOK", service{Social, "Meta", "Facebook, Instagram or WhatsApp"}},
	{"META PLATFORMS", service{Social, "Meta", "Facebook, Instagram or WhatsApp"}},
	{"TIKTOK", service{Social, "TikTok", "TikTok"}},
	{"BYTEDANCE", service{Social, "TikTok", "TikTok"}},
	{"TWITCH", service{Video, "Twitch", "Watching Twitch"}},
	{"GOOGLE", service{Browsing, "Google", "Google"}},
	{"APPLE", service{Browsing, "Apple", "Apple"}},
	{"MICROSOFT", service{Browsing, "Microsoft", "Microsoft"}},
	{"AMAZON", service{Browsing, "Amazon", "a service on Amazon's cloud"}},
	{"CLOUDFLARE", service{Browsing, "Cloudflare", "a site behind Cloudflare"}},
	{"AKAMAI", service{Browsing, "Akamai", "a site on Akamai"}},
	{"FASTLY", service{Browsing, "Fastly", "a site on Fastly"}},
	{"GITHUB", service{Browsing, "GitHub", "GitHub"}},
	/* Hosting companies (1.209.1): a server rented from one says only
	 * that -- known, not "not recognised" -- as a big cloud does. */
	{"HETZNER", service{Browsing, "Hetzner", "a server at Hetzner"}},
	{"OVH", service{Browsing, "OVH", "a server at OVH"}},
	{"DIGITALOCEAN", service{Browsing, "DigitalOcean", "a server at DigitalOcean"}},
	{"LINODE", service{Browsing, "Linode", "a server at Linode"}},
	{"LEASEWEB", service{Browsing, "Leaseweb", "a server at Leaseweb"}},
	{"CONTABO", service{Browsing, "Contabo", "a server at Contabo"}},
	{"SCALEWAY", service{Browsing, "Scaleway", "a server at Scaleway"}},
	{"VULTR", service{Browsing, "Vultr", "a server at Vultr"}},
	{"THE CONSTANT COMPANY", service{Browsing, "Vultr", "a server at Vultr"}},
	{"CHOOPA", service{Browsing, "Vultr", "a server at Vultr"}},
	{"ONLINE S.A.S", service{Browsing, "Scaleway", "a server at Scaleway"}},
	{"ORACLE", service{Browsing, "Oracle", "a service on Oracle's cloud"}},
	{"ALIBABA", service{Browsing, "Alibaba", "a service on Alibaba's cloud"}},
	{"TENCENT", service{Browsing, "Tencent", "a service on Tencent's cloud"}},
	{"IONOS", service{Browsing, "IONOS", "a server at IONOS"}},
	{"TRANSIP", service{Browsing, "TransIP", "a server at TransIP"}},
}

type portGuess struct {
	proto      string
	lo, hi     uint16
	group, say string
}

// byPort: what a port says when nothing else does -- the basis of a guess, never of "known".
var byPort = []portGuess{
	{"udp", 51820, 51820, VPN, "a VPN (WireGuard's port)"},
	{"udp", 1194, 1194, VPN, "a VPN (OpenVPN's port)"},
	{"tcp", 1194, 1194, VPN, "a VPN (OpenVPN's port)"},
	{"udp", 500, 500, VPN, "a VPN (IPsec)"},
	{"udp", 4500, 4500, VPN, "a VPN (IPsec)"},
	{"tcp", 1723, 1723, VPN, "a VPN (PPTP)"},
	{"udp", 3478, 3481, Calls, "a call (STUN and TURN, which calls use)"},
	{"udp", 19302, 19309, Calls, "a call (Google's STUN)"},
	{"udp", 123, 123, System, "keeping time (NTP)"},
	{"tcp", 853, 853, System, "DNS over TLS, past the panel's own DNS"},
	{"udp", 53, 53, System, "DNS, past the panel's own"},
	{"tcp", 53, 53, System, "DNS, past the panel's own"},
	{"tcp", 22, 22, Browsing, "SSH, a remote login"},
	{"tcp", 3389, 3389, Browsing, "remote desktop"},
	{"tcp", 25, 25, Mail, "sending e-mail"},
	{"tcp", 465, 465, Mail, "sending e-mail"},
	{"tcp", 587, 587, Mail, "sending e-mail"},
	{"tcp", 143, 143, Mail, "e-mail (IMAP)"},
	{"tcp", 993, 993, Mail, "e-mail (IMAP)"},
	{"tcp", 110, 110, Mail, "e-mail (POP)"},
	{"tcp", 995, 995, Mail, "e-mail (POP)"},
	{"tcp", 5223, 5223, Calls, "Apple notifications"},
	{"tcp", 6881, 6889, Browsing, "file sharing (BitTorrent)"},
	{"udp", 6881, 6889, Browsing, "file sharing (BitTorrent)"},
	{"udp", 3074, 3074, Games, "an online game (Xbox's port)"},
	{"udp", 9308, 9308, Games, "an online game (PlayStation's port)"},
	{"tcp", 443, 443, Browsing, "an encrypted web connection"},
	{"udp", 443, 443, Browsing, "an encrypted web connection (QUIC)"},
	{"tcp", 80, 80, Browsing, "a plain web connection"},
}

/* E-mail (1.180.1; design/appliances.md, decision 358): a mail port names
 * the provider by the name looked up, or by who owns the address --
 * Google's address on IMAP's port is Gmail, not "Google". */
var mailByName = map[string]string{
	"gmail.com": "Gmail", "googlemail.com": "Gmail",
	"outlook.com": "Outlook", "office365.com": "Outlook", "hotmail.com": "Outlook", "live.com": "Outlook",
	"icloud.com": "iCloud Mail", "me.com": "iCloud Mail", "yahoo.com": "Yahoo Mail", "aol.com": "AOL Mail",
	"proton.me": "Proton Mail", "protonmail.ch": "Proton Mail", "fastmail.com": "Fastmail",
	"zoho.com": "Zoho Mail", "gmx.net": "GMX", "gmx.com": "GMX", "ziggo.nl": "Ziggo Mail", "kpnmail.nl": "KPN Mail",
}

var mailByOwner = []struct{ match, name, owner string }{
	{"GOOGLE", "Gmail", "Google"}, {"MICROSOFT", "Outlook", "Microsoft"}, {"APPLE", "iCloud Mail", "Apple"},
	{"YAHOO", "Yahoo Mail", "Yahoo"}, {"OATH", "Yahoo Mail", "Yahoo"}, {"PROTON", "Proton Mail", "Proton"},
	{"FASTMAIL", "Fastmail", "Fastmail"},
}

// mailService is who a mail connection is with: by the name, the owner, or the name's site.
func mailService(name, owner string) (who, basis string) {
	l := strings.Split(strings.TrimSuffix(strings.ToLower(name), "."), ".")
	for i := 0; name != "" && i < len(l)-1; i++ {
		if m, ok := mailByName[strings.Join(l[i:], ".")]; ok {
			return m, "the device looked up " + name
		}
	}
	upper := strings.ToUpper(owner)
	for _, o := range mailByOwner {
		if strings.Contains(upper, o.match) {
			if name != "" {
				return o.name, "the device looked up " + name + ", on " + o.owner + "'s network"
			}
			return o.name, "the address is " + o.owner + "'s"
		}
	}
	if name != "" {
		return Site(name), "the device looked up " + name
	}
	return "", ""
}

func portOf(proto string, port uint16) (portGuess, bool) {
	for _, p := range byPort {
		if p.proto == proto && port >= p.lo && port <= p.hi {
			return p, true
		}
	}
	return portGuess{}, false
}

/* Site is a name as the page says it: its registrable part, "github.com"
 * for "api.github.com", "bbc.co.uk" for "www.bbc.co.uk" (a second level
 * under a two-letter country where that level is short: co, com, org,
 * net, ac, gov). */
func Site(name string) string {
	l := strings.Split(strings.TrimSuffix(strings.ToLower(name), "."), ".")
	if len(l) <= 2 {
		return strings.Join(l, ".")
	}
	n := 2
	if len(l[len(l)-1]) == 2 {
		switch l[len(l)-2] {
		case "co", "com", "org", "net", "ac", "gov", "or", "ne", "edu":
			n = 3
		}
	}
	return strings.Join(l[len(l)-n:], ".")
}

// lookupName is the longest suffix of name in byName, and that suffix.
func lookupName(name string) (service, string, bool) {
	l := strings.Split(strings.TrimSuffix(strings.ToLower(name), "."), ".")
	for i := 0; i < len(l)-1; i++ {
		k := strings.Join(l[i:], ".")
		if s, ok := byName[k]; ok {
			return s, k, true
		}
	}
	return service{}, "", false
}

// Classify is the guess for one connection.
func Classify(in In) Guess {
	if in.Dir == "in" {
		g := Guess{Group: Outside, Service: "From outside", Known: true,
			Doing: "From outside, to port " + strconv.Itoa(int(in.Local)),
			Basis: "Opened from the internet, through a port this panel forwards."}
		if p, ok := portOf(in.Proto, in.Local); ok {
			g.Doing = "From outside: " + p.say
		}
		return g
	}
	/* The panel's own DNS asking the resolver it forwards to (1.168.0):
	 * no device looked that address up -- the panel was told it, in its
	 * DNS settings or by the line -- so it was "not recognised", once for
	 * every lookup it passed on. */
	if in.Dir == "self" && in.Name == "" && (in.Port == 53 || (in.Port == 853 && in.Proto == "tcp")) {
		return Guess{Group: System, Service: "DNS", Doing: "Asking names for the house", Known: true,
			Basis: "This panel answers the devices' lookups, and asks this resolver for what it does not know yet."}
	}
	/* And encrypted, over HTTPS (1.210.2): with Encrypted DNS on, the
	 * panel asks Quad9 or Cloudflare on 443 -- the operator's "This panel,
	 * Not recognised, 9.9.9.9 TCP 443". Only at a public DNS service's
	 * address: 443 elsewhere is anything at all. */
	if who, ok := publicDNS[in.Addr]; ok && in.Dir == "self" && in.Port == 443 && in.Proto == "tcp" {
		return Guess{Group: System, Service: "DNS", Doing: "Asking names for the house, encrypted (" + who + ")", Known: true,
			Basis: "This panel answers the devices' lookups, and asks " + who + " over HTTPS for what it does not know yet: Encrypted DNS, in the DNS settings.",
			About: "panel's own lookups, encrypted so the provider can't read which sites the house visits.",
			Block: "Nothing at home could look up names: the internet would seem down."}
	}
	/* A ping (1.209.1): the operator's "This panel" and "media" were "Not
	 * recognised" for 9.9.9.9 -- each panel checking its line, an echo to
	 * the modem, 1.1.1.1 and 9.9.9.9 every ten seconds. A ping carries
	 * nothing but itself. */
	if in.Proto == "icmp" || in.Proto == "icmpv6" {
		who := in.Addr
		if w, ok := publicDNS[in.Addr]; ok {
			who = w + " (" + in.Addr + ")"
		} else if in.Name != "" {
			who = in.Name
		}
		if in.Dir == "self" {
			return Guess{Group: System, Service: "The line", Doing: "Checking the internet is up (ping)", Known: true,
				Basis: "A ping to " + who + ".",
				About: "panel pings the modem, 1.1.1.1 and 9.9.9.9 every ten seconds to know whether the internet is up: the outages on the Status page."}
		}
		return Guess{Group: System, Service: "Ping", Doing: "Checking the connection (ping)", Known: true,
			Basis: "A ping to " + who + ": a device checking it can reach it. Another panel checks its line this way.",
			About: "A ping carries nothing but the question whether the other end answers."}
	}
	/* A public DNS service asked directly (1.209.0): past the panel's DNS,
	 * and its ad blocking -- the operator's "media" asking Quad9 was "not
	 * recognised". Plain on 53, DNS over TLS on 853, over HTTPS on 443. */
	if who, ok := publicDNS[in.Addr]; ok && in.Dir != "self" {
		how := map[uint16]string{53: "", 853: " over TLS", 443: " over HTTPS"}
		if h, known := how[in.Port]; known {
			return Guess{Group: Around, Service: who, Doing: "Asking names past panel's DNS (" + who + ")", Known: true,
				Basis: "The address is " + who + "'s, a public DNS service, asked" + h + " on port " + strconv.Itoa(int(in.Port)) + ".",
				About: "This device looks names up itself, not through panel: those lookups skip panel's ad blocking and its names for devices at home.",
				Block: "Most devices then fall back to panel's DNS. Some apps stop until they can reach their own; better, set the device to use panel for DNS."}
		}
	}
	if p, ok := portOf(in.Proto, in.Port); ok && p.group == Mail {
		if who, why := mailService(in.Name, in.Owner); who != "" {
			doing := "Reading e-mail"
			if strings.HasPrefix(p.say, "sending") {
				doing = "Sending e-mail"
			}
			return Guess{Group: Mail, Service: who, Doing: doing + " (" + who + ")", Known: true,
				Basis: strings.ToUpper(why[:1]) + why[1:] + "; port " + strconv.Itoa(int(in.Port)) + " is " + p.say + "."}
		}
	}
	if s, k, ok := lookupName(in.Name); ok {
		n, ok := notes[k]
		if !ok {
			n = groupNotes[s.group]
		}
		return Guess{Group: s.group, Service: s.name, Doing: s.doing, Known: true,
			Basis: "The device looked up " + in.Name + ", which is " + s.name + "'s.", About: n.about, Block: n.block}
	}
	if in.Name != "" {
		if g, ok := fromList(in.Name); ok {
			return g
		}
	}
	upper := strings.ToUpper(in.Owner)
	var owned *service
	for _, o := range byOwner {
		if in.Owner != "" && strings.Contains(upper, o.match) {
			s := o.svc
			owned = &s
			break
		}
	}
	if in.Name != "" {
		site := Site(in.Name)
		g := Guess{Group: Browsing, Service: site, Doing: "Browsing " + site, Known: true,
			Basis: "The device looked up " + in.Name + "."}
		if owned != nil && owned.group != Browsing {
			g.Group, g.Service, g.Doing = owned.group, owned.name, owned.doing
			g.Basis = "The device looked up " + in.Name + ", on " + owned.name + "'s network."
		}
		if p, ok := portOf(in.Proto, in.Port); ok && p.group != Browsing && g.Group == Browsing {
			g.Group, g.Doing = p.group, strings.ToUpper(p.say[:1])+p.say[1:]+", "+site
		}
		return g
	}
	if owned != nil {
		return Guess{Group: owned.group, Service: owned.name, Doing: owned.doing, Known: true,
			Basis: "No device looked it up by name; the address is " + owned.name + "'s."}
	}
	g := Guess{Group: Unknown, Service: "", Doing: "Not recognised", Known: false,
		Basis: "No device looked this address up by name, and its owner is not one the panel knows."}
	if p, ok := portOf(in.Proto, in.Port); ok {
		g.Service = p.say
		g.Basis = "No device looked this address up by name, so it got it some other way. Port " +
			strconv.Itoa(int(in.Port)) + " over " + strings.ToUpper(in.Proto) + " suggests " + p.say + "."
	}
	return g
}
