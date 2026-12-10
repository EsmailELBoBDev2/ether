package problems

import (
	"cmp"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Problem types.
const (
	TypePlaybackNeverStarted = "playback.never_started"
	TypePlaybackFailed       = "playback.failed"
	TypePlaybackStalls       = "playback.stalls"
	TypePlaybackSlowStart    = "playback.slow_start"
	TypePlaybackFailover     = "playback.failover"
	TypePlaybackAdmission    = "playback.admission_denied"
	TypeStreamLimit          = "playback.stream_limit"
	TypeTranscodeFallback    = "playback.transcode_fallback"
	TypeIndexerOutage        = "indexer.outage"
	TypeIndexerFailing       = "indexer.failing"
	TypeIndexerBudget        = "indexer.budget"
	TypeIndexerRateLimited   = "indexer.rate_limited"
	TypeProviderAuth         = "provider.auth"
	TypeProviderOutage       = "provider.outage"
	TypeProviderQuota        = "provider.quota"
	TypeProviderSaturated    = "provider.saturated"
	TypeDebridFailed         = "provider.debrid_failed"
	TypeLiveInputLost        = "livetv.input_lost"
	TypeLiveInputStalled     = "livetv.input_stalled"
	TypeLiveDegraded         = "livetv.source_degraded"
	TypeLiveProviderAuth     = "livetv.provider_auth"
	TypeLiveProviderLimit    = "livetv.provider_limit"
	TypeLiveGuide            = "livetv.guide"
	TypeLibrarySync          = "library.sync"
	TypeMetadata             = "library.metadata"
	TypePluginHealth         = "plugin.health"
	TypePluginJob            = "plugin.job"
	TypeBackupFailed         = "backup.failed"
	TypeCacheFull            = "cache.full"
	TypeDiskLow              = "system.disk_low"
	TypeNodeLost             = "cluster.node_lost"
	TypeDatabase             = "cluster.database"
	TypeFlowFailed           = "flows.failed"
	TypeSignInFailures       = "auth.sign_in_failures"
	TypeServerCrashed        = "server.crashed"
	TypeHeartbeat            = "server.heartbeat"
	TypeHealth               = "system.health"
)

// Fix action names, run by POST /api/problems/{id}/actions/{action}.
const (
	ActionBackupNow    = "backup-now"
	ActionRefreshGuide = "refresh-guide"
)

// spec is the fixed text and advice for one problem type.
type spec struct {
	severity string
	// quiet resolves an open problem by itself after this long without a
	// new occurrence, for kinds that have no recovery signal. Zero waits
	// for recovery or the owner.
	quiet       time.Duration
	headline    func(r *record) string
	summary     func(r *record) string
	alreadyDone []string
	fixes       []Fix
	// action is offered as the first fix when the app can run it.
	action string
}

// catalog holds the recommendations for every problem type. The language
// model is optional: these are always shown.
var catalog = map[string]spec{
	TypePlaybackNeverStarted: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string {
			return fmt.Sprintf("%s couldn't start %s", r.Subject.Name, plural(titleCount(r), "title", "titles"))
		},
		summary: func(r *record) string {
			return fmt.Sprintf("Someone pressed Play on %s and it never began. The last reason was: %s.", r.Subject.Name, cmp.Or(r.Facts["reason"], "no reason was given"))
		},
		alreadyDone: []string{"Tried every other matching copy before giving up", "Recorded each attempt in Activity › History"},
		fixes: []Fix{
			{Label: "See these attempts in History", Href: "/activity/history", Kind: "link"},
			{Label: "Check your sources", Href: "/sources", Kind: "link"},
		},
	},
	TypePlaybackFailed: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string {
			return fmt.Sprintf("%s stopped playing %s", r.Subject.Name, plural(titleCount(r), "title", "titles"))
		},
		summary: func(r *record) string {
			return fmt.Sprintf("Playback on %s stopped partway through. The last reason was: %s.", r.Subject.Name, cmp.Or(r.Facts["reason"], "no reason was given"))
		},
		alreadyDone: []string{"Tried to switch to another copy before stopping", "Recorded each Play in Activity › History"},
		fixes: []Fix{
			{Label: "See these Plays in History", Href: "/activity/history", Kind: "link"},
			{Label: "Review playback settings", Href: "/playback", Kind: "link"},
		},
	},
	TypePlaybackStalls: {severity: Warning, quiet: 6 * time.Hour,
		headline: func(r *record) string {
			return fmt.Sprintf("%s keeps pausing to buffer", r.Subject.Name)
		},
		summary: func(r *record) string {
			return fmt.Sprintf("Playback on %s stopped to load more video %s. This usually means the connection to that device is too slow for the picture quality.", r.Subject.Name, plural(r.Occurrences, "time", "times"))
		},
		alreadyDone: []string{"Kept the stream going and measured each pause"},
		fixes: []Fix{
			{Label: "Look at this device's Plays", Href: "/activity/experience", Kind: "link"},
			{Label: "Lower quality for remote viewers", Href: "/playback", Kind: "link"},
		},
	},
	TypePlaybackSlowStart: {severity: Info, quiet: 24 * time.Hour,
		headline: func(r *record) string {
			return fmt.Sprintf("%s is slow to start playing", r.Subject.Name)
		},
		summary: func(r *record) string {
			return fmt.Sprintf("Titles on %s took about %s seconds to show a picture, much longer than usual.", r.Subject.Name, cmp.Or(r.Facts["seconds"], "many"))
		},
		alreadyDone: []string{"Measured how long each Play took to start"},
		fixes: []Fix{
			{Label: "See start times", Href: "/activity/experience", Kind: "link"},
			{Label: "Check your sources", Href: "/sources", Kind: "link"},
		},
	},
	TypePlaybackFailover: {severity: Info, quiet: 24 * time.Hour,
		headline: func(r *record) string {
			return fmt.Sprintf("%s keeps switching copies", r.Subject.Name)
		},
		summary: func(r *record) string {
			return fmt.Sprintf("Ether had to switch %s to another copy %s while people watched. The copies it picks first may be damaged.", r.Subject.Name, plural(r.Occurrences, "time", "times"))
		},
		alreadyDone: []string{"Switched to a working copy each time so playback continued"},
		fixes:       []Fix{{Label: "Review copies of this title", Href: "/releases", Kind: "link"}},
	},
	TypePlaybackAdmission: {severity: Info, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s keeps being turned away", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("A playback rule stopped %s from watching %s. The last reason was: %s.", r.Subject.Name, plural(r.Occurrences, "time", "times"), cmp.Or(r.Facts["reason"], "a rule"))
		},
		alreadyDone: []string{"Applied the viewer's rules as set"},
		fixes:       []Fix{{Label: "Review this viewer's rules", Href: "/viewers", Kind: "link"}},
	},
	TypeStreamLimit: {severity: Info, quiet: 6 * time.Hour,
		headline: func(r *record) string { return "Viewers hit the stream limit" },
		summary: func(r *record) string {
			return fmt.Sprintf("Plays were refused because the server already had %s streams running.", cmp.Or(r.Facts["limit"], "its maximum"))
		},
		alreadyDone: []string{"Kept the streams already running"},
		fixes:       []Fix{{Label: "Change the stream limit", Href: "/playback", Kind: "link"}},
	},
	TypeTranscodeFallback: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s isn't working for video conversion", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("Ether tried to use %s to convert video and it failed, so it used the processor instead. That works but uses much more power and allows fewer streams at once.", r.Subject.Name)
		},
		alreadyDone: []string{"Switched to processor conversion so playback continued"},
		fixes:       []Fix{{Label: "Check video conversion settings", Href: "/playback", Kind: "link"}},
	},
	TypeIndexerOutage: {severity: Warning,
		headline: func(r *record) string { return fmt.Sprintf("%s isn't answering", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("Searches to %s kept failing, so Ether paused it. New titles may not be found until it works again.", r.Subject.Name)
		},
		alreadyDone: []string{"Paused searches to this indexer", "Kept searching your other indexers", "Will try it again by itself"},
		fixes:       []Fix{{Label: "Open indexer settings", Href: "/sources/indexers", Kind: "link"}},
	},
	TypeIndexerFailing: {severity: Warning, quiet: 6 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("Searches to %s keep failing", r.Subject.Name) },
		summary: func(r *record) string {
			status := ""
			if r.Facts["status"] != "" {
				status = " It answered with error " + r.Facts["status"] + "."
			}
			return fmt.Sprintf("Many requests to %s failed in a short time.%s Its address, key or account may need attention.", r.Subject.Name, status)
		},
		alreadyDone: []string{"Kept searching your other indexers"},
		fixes:       []Fix{{Label: "Open indexer settings", Href: "/sources/indexers", Kind: "link"}},
	},
	TypeIndexerBudget: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s reached its daily limit", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s allows %s %s a day and they are used up. Ether won't use it again until the limit resets.", r.Subject.Name, cmp.Or(r.Facts["limit"], "only so many"), metricName(r.Facts["metric"]))
		},
		alreadyDone: []string{"Stopped using this indexer until its limit resets", "Kept searching your other indexers"},
		fixes: []Fix{
			{Label: "See indexer usage", Href: "/sources/usage", Kind: "link"},
			{Label: "Open indexer settings", Href: "/sources/indexers", Kind: "link"},
		},
	},
	TypeIndexerRateLimited: {severity: Info, quiet: 6 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s keeps asking Ether to slow down", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s refused requests because too many arrived too quickly.", r.Subject.Name)
		},
		alreadyDone: []string{"Waited before asking again"},
		fixes:       []Fix{{Label: "See indexer usage", Href: "/sources/usage", Kind: "link"}},
	},
	TypeProviderAuth: {severity: Critical,
		headline: func(r *record) string { return fmt.Sprintf("%s rejected Ether's sign-in", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s won't accept the saved account details, so nothing can be played through it. The password or key may have changed, or the account may have expired.", r.Subject.Name)
		},
		alreadyDone: []string{"Stopped using this provider so other sources are tried first"},
		fixes:       []Fix{{Label: "Update the account details", Href: providerHref, Kind: "link"}},
	},
	TypeProviderOutage: {severity: Critical,
		headline: func(r *record) string { return fmt.Sprintf("%s is down", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s stopped responding. Titles that need it can't play until it's back.", r.Subject.Name)
		},
		alreadyDone: []string{"Used your other providers where possible", "Will keep checking it by itself"},
		fixes:       []Fix{{Label: "Open provider settings", Href: providerHref, Kind: "link"}},
	},
	TypeProviderQuota: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s ran out of its allowance", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("Your %s account has used everything its plan allows for now.", r.Subject.Name)
		},
		alreadyDone: []string{"Used your other providers where possible"},
		fixes:       []Fix{{Label: "Open provider settings", Href: providerHref, Kind: "link"}},
	},
	TypeProviderSaturated: {severity: Info, quiet: 6 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s ran out of connections", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("Every connection your %s plan allows (%s) was busy, so some video had to wait.", r.Subject.Name, cmp.Or(r.Facts["max"], "all of them"))
		},
		alreadyDone: []string{"Shared the connections between the streams that needed them"},
		fixes:       []Fix{{Label: "Open provider settings", Href: "/sources/usenet", Kind: "link"}},
	},
	TypeDebridFailed: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s keeps failing to prepare titles", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s couldn't get %s ready to play.", r.Subject.Name, plural(titleCount(r), "title", "titles"))
		},
		alreadyDone: []string{"Tried other copies of each title"},
		fixes:       []Fix{{Label: "Open debrid settings", Href: "/sources/debrid", Kind: "link"}},
	},
	TypeLiveInputLost: {severity: Warning,
		headline: func(r *record) string { return fmt.Sprintf("%s lost its signal", r.Subject.Name) },
		summary: func(r *record) string {
			extra := " There is no backup source for it."
			if r.Facts["hasBackup"] == "true" {
				extra = " Ether switched to its backup source."
			}
			return fmt.Sprintf("%s stopped sending video and didn't come back after several tries.%s", r.Subject.Name, extra)
		},
		alreadyDone: []string{"Reconnected several times", "Switched to a backup source when one was set up"},
		fixes:       []Fix{{Label: "Open channels", Href: "/livetv/channels", Kind: "link"}},
	},
	TypeLiveInputStalled: {severity: Info, quiet: 6 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s keeps stalling", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s stopped sending video for a moment %s.", r.Subject.Name, plural(r.Occurrences, "time", "times"))
		},
		alreadyDone: []string{"Reconnected each time"},
		fixes:       []Fix{{Label: "Open channels", Href: "/livetv/channels", Kind: "link"}},
	},
	TypeLiveDegraded: {severity: Info, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s has a poor picture", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("Video from %s often arrives damaged or freezes. Another source for this channel may work better.", r.Subject.Name)
		},
		alreadyDone: []string{"Kept the channel playing and measured the damage"},
		fixes:       []Fix{{Label: "Open channels", Href: "/livetv/channels", Kind: "link"}},
	},
	TypeLiveProviderAuth: {severity: Critical, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s rejected Ether's sign-in", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s won't accept the saved account details, so its channels can't play.", r.Subject.Name)
		},
		alreadyDone: []string{"Stopped tuning channels from this provider"},
		fixes:       []Fix{{Label: "Update the account details", Href: "/sources/iptv", Kind: "link"}},
	},
	TypeLiveProviderLimit: {severity: Warning, quiet: 6 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s has no free connections", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s lets you watch %s channels at once and all were in use, so another channel couldn't start.", r.Subject.Name, cmp.Or(r.Facts["max"], "only a few"))
		},
		alreadyDone: []string{"Kept the channels already playing"},
		fixes:       []Fix{{Label: "Change the connection limit", Href: "/sources/iptv", Kind: "link"}},
	},
	TypeLiveGuide: {severity: Warning, action: ActionRefreshGuide,
		headline: func(r *record) string { return fmt.Sprintf("The guide from %s isn't updating", r.Subject.Name) },
		summary: func(r *record) string {
			stale := ""
			if h := r.Facts["staleHours"]; h != "" && h != "0" {
				stale = " It is " + h + " hours old."
			}
			return fmt.Sprintf("Ether couldn't download new guide data from %s.%s Viewers may see old or missing programmes.", r.Subject.Name, stale)
		},
		alreadyDone: []string{"Kept showing the last guide it had", "Will try again by itself"},
		fixes:       []Fix{{Label: "Open guide data", Href: "/livetv/guide-data", Kind: "link"}},
	},
	TypeLibrarySync: {severity: Warning,
		headline: func(r *record) string { return fmt.Sprintf("%s couldn't be updated", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("Ether tried to update %s and it failed. New titles won't appear until an update works.", r.Subject.Name)
		},
		alreadyDone: []string{"Kept everything already in the library", "Will try again on the next update"},
		fixes:       []Fix{{Label: "Open libraries", Href: "/libraries", Kind: "link"}},
	},
	TypeMetadata: {severity: Info, quiet: 24 * time.Hour,
		headline: func(r *record) string {
			return fmt.Sprintf("%s couldn't fill in details for %s", r.Subject.Name, plural(titleCount(r), "title", "titles"))
		},
		summary: func(r *record) string {
			return fmt.Sprintf("Posters, descriptions or episode lists may be missing because %s didn't answer.", r.Subject.Name)
		},
		alreadyDone: []string{"Kept the details it already had", "Will try again later"},
		fixes:       []Fix{{Label: "Open metadata settings", Href: "/metadata", Kind: "link"}},
	},
	TypePluginHealth: {severity: Warning,
		headline: func(r *record) string { return fmt.Sprintf("%s stopped working", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("The %s plugin isn't responding properly. What it adds to Ether may be missing.", r.Subject.Name)
		},
		alreadyDone: []string{"Restarted the plugin"},
		fixes:       []Fix{{Label: "Open plugins", Href: "/plugins", Kind: "link"}},
	},
	TypePluginJob: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s keeps failing a task", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("The %s plugin's task %q failed more than once.", r.Subject.Name, cmp.Or(r.Facts["job"], "background"))
		},
		alreadyDone: []string{"Will run the task again on schedule"},
		fixes:       []Fix{{Label: "Open plugins", Href: "/plugins", Kind: "link"}},
	},
	TypeBackupFailed: {severity: Critical, action: ActionBackupNow,
		headline: func(r *record) string { return "Backups are failing" },
		summary: func(r *record) string {
			return "Ether couldn't save a backup. If something goes wrong with the server, recent changes could be lost."
		},
		alreadyDone: []string{"Kept your older backups", "Will try again by itself"},
		fixes:       []Fix{{Label: "Open backups", Href: "/maintenance/backups", Kind: "link"}},
	},
	TypeCacheFull: {severity: Warning,
		headline: func(r *record) string { return "The cache is full" },
		summary: func(r *record) string {
			return "The space set aside for the cache is used up, so Ether has to throw away older video to make room. Starting titles may be slower."
		},
		alreadyDone: []string{"Removed the oldest cached video first"},
		fixes:       []Fix{{Label: "Change the cache size", Href: "/cache", Kind: "link"}},
	},
	TypeDiskLow: {severity: Critical, quiet: 6 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("%s is almost full", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s is %s%% full. When it fills up, Ether can't save settings, backups or video.", r.Subject.Name, cmp.Or(trimFloat(r.Facts["percent"]), "almost 100"))
		},
		alreadyDone: []string{"Kept running normally for now"},
		fixes: []Fix{
			{Label: "Change the cache size", Href: "/cache", Kind: "link"},
			{Label: "Open backups", Href: "/maintenance/backups", Kind: "link"},
		},
	},
	TypeNodeLost: {severity: Critical,
		headline: func(r *record) string { return fmt.Sprintf("%s went offline", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("%s stopped checking in with the other servers. Its work moved to the servers still running.", r.Subject.Name)
		},
		alreadyDone: []string{"Moved work to the servers still running"},
		fixes:       []Fix{{Label: "Open servers", Href: "/cluster", Kind: "link"}},
	},
	TypeDatabase: {severity: Critical,
		headline: func(r *record) string { return "The shared database is unreachable" },
		summary: func(r *record) string {
			return "Ether couldn't reach its shared database. Changes are held and saved once it is back."
		},
		alreadyDone: []string{"Held changes to save later", "Kept playback going where possible"},
		fixes:       []Fix{{Label: "Open servers", Href: "/cluster", Kind: "link"}},
	},
	TypeFlowFailed: {severity: Warning, quiet: 24 * time.Hour,
		headline: func(r *record) string {
			if r.Facts["disabled"] == "true" {
				return fmt.Sprintf("%s was turned off after failing", r.Subject.Name)
			}
			return fmt.Sprintf("%s keeps failing", r.Subject.Name)
		},
		summary: func(r *record) string {
			return fmt.Sprintf("The flow %s didn't finish %s.", r.Subject.Name, plural(r.Occurrences, "time", "times"))
		},
		alreadyDone: []string{"Recorded each run"},
		fixes:       []Fix{{Label: "Open this flow", Href: flowHref, Kind: "link"}},
	},
	TypeSignInFailures: {severity: Warning, quiet: 6 * time.Hour,
		headline: func(r *record) string { return fmt.Sprintf("Many failed sign-ins as %s", r.Subject.Name) },
		summary: func(r *record) string {
			return fmt.Sprintf("Someone tried to sign in as %s and failed %s in a short time. It may be a forgotten password, or someone guessing.", r.Subject.Name, plural(r.Occurrences, "time", "times"))
		},
		alreadyDone: []string{"Slowed down further sign-in attempts"},
		fixes:       []Fix{{Label: "Review sign-in security", Href: "/viewers/security", Kind: "link"}},
	},
	TypeServerCrashed: {severity: Critical, quiet: 24 * time.Hour,
		headline: func(r *record) string {
			if r.Occurrences > 1 {
				return fmt.Sprintf("Ether stopped unexpectedly %s", plural(r.Occurrences, "time", "times"))
			}
			return "Ether stopped unexpectedly"
		},
		summary: func(r *record) string {
			return "The server process ended without a normal shutdown and was started again. Anyone watching at the time was interrupted."
		},
		alreadyDone: []string{"Started again", "Sent Server crashed to the destinations that want it"},
		fixes: []Fix{
			{Label: "Choose who gets crash alerts", Href: "/notifications/channels", Kind: "link"},
			{Label: "Check for updates", Href: "/maintenance/updates", Kind: "link"},
		},
	},
	TypeHeartbeat: {severity: Warning,
		headline: func(r *record) string { return "The uptime heartbeat isn't getting through" },
		summary: func(r *record) string {
			return "Ether pings your uptime monitor once a minute and the pings are failing. Your monitor may report Ether as down when it isn't."
		},
		alreadyDone: []string{"Kept trying every minute"},
		fixes:       []Fix{{Label: "Check the heartbeat address", Href: "/notifications", Kind: "link"}},
	},
	TypeHealth: {severity: Warning,
		headline: func(r *record) string { return fmt.Sprintf("%s needs attention", r.Subject.Name) },
		summary: func(r *record) string {
			return cmp.Or(r.Facts["summary"], fmt.Sprintf("%s reported a problem.", r.Subject.Name))
		},
		alreadyDone: []string{"Kept checking it"},
		fixes:       []Fix{{Label: "Open the dashboard", Href: "/", Kind: "link"}},
	},
}

// Markers in fix hrefs filled from the problem.
const (
	providerHref = "{provider}"
	flowHref     = "{flow}"
)

func specFor(typ string) spec {
	if sp, ok := catalog[typ]; ok {
		return sp
	}
	return spec{severity: Warning,
		headline: func(r *record) string { return fmt.Sprintf("%s needs attention", cmp.Or(r.Subject.Name, "Something")) },
		summary:  func(r *record) string { return "Ether noticed something going wrong." },
	}
}

// fixesFor resolves hrefs and adds the action fix when it can run.
func (s *Service) fixesFor(r *record) []Fix {
	sp := specFor(r.Type)
	out := make([]Fix, 0, len(sp.fixes)+1)
	if sp.action != "" && r.Status == StatusOpen {
		if a, ok := s.opts.Actions[sp.action]; ok {
			out = append(out, Fix{Label: a.Label, Kind: "action", Action: sp.action,
				Href: "/ether/api/problems/" + url.PathEscape(r.ID) + "/actions/" + sp.action})
		}
	}
	for _, f := range sp.fixes {
		switch f.Href {
		case providerHref:
			f.Href = "/sources/usenet"
			if strings.Contains(strings.ToLower(r.Facts["kind"]), "debrid") {
				f.Href = "/sources/debrid"
			}
		case flowHref:
			f.Href = "/flows/" + url.PathEscape(r.Subject.ID)
		}
		out = append(out, f)
	}
	return out
}

func titleCount(r *record) int {
	if n := len(r.Affected.Titles); n > 0 {
		return n
	}
	return max(1, r.Occurrences)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	if one == "time" && n == 2 {
		return "twice"
	}
	return strconv.Itoa(n) + " " + many
}
