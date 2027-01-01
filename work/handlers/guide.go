package handlers

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"kptv-proxy/work/config"
	"kptv-proxy/work/proxy"
	"kptv-proxy/work/types"
	"kptv-proxy/work/utils"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/mux"
)

type guideXMLTV struct {
	Channels   []guideXMLTVChannel   `xml:"channel"`
	Programmes []guideXMLTVProgramme `xml:"programme"`
}

type guideXMLTVChannel struct {
	ID           string                 `xml:"id,attr"`
	Source       string                 `xml:"kptv-source,attr"`
	DisplayNames []guideXMLTVDisplayTag `xml:"display-name"`
	Icon         *guideXMLTVIcon        `xml:"icon"`
}

type guideXMLTVDisplayTag struct {
	Value string `xml:",chardata"`
}

type guideXMLTVIcon struct {
	Src string `xml:"src,attr"`
}

type guideXMLTVProgramme struct {
	Channel string            `xml:"channel,attr"`
	Source  string            `xml:"kptv-source,attr"`
	Start   string            `xml:"start,attr"`
	Stop    string            `xml:"stop,attr"`
	Title   guideXMLTVTextTag `xml:"title"`
	Desc    guideXMLTVTextTag `xml:"desc"`
}

type guideXMLTVTextTag struct {
	Value string `xml:",chardata"`
}

type guideChannelOut struct {
	ChannelID   string `json:"channelId"`
	DisplayName string `json:"displayName"`
	ChannelNumber string `json:"channelNumber,omitempty"`
	Icon        string `json:"icon,omitempty"`
	StreamURL   string `json:"streamUrl"`
	GroupTitle  string `json:"groupTitle,omitempty"`
	TVGName     string `json:"tvgName,omitempty"`
}

type guideProgrammeOut struct {
	Start string `json:"start"`
	Stop  string `json:"stop"`
	Title string `json:"title"`
	Desc  string `json:"desc,omitempty"`
}

type guideChannelAccess struct {
	DisplayName string
	ChannelNumber string
	Icon        string
	StreamURL   string
	GroupTitle  string
	TVGName     string
	ChannelID   string
	AllowedEPGSources map[string]struct{}
}

// HandleGuidePage serves a lightweight channel guide HTML page for XC users.
func HandleGuidePage(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		username := vars["username"]
		password := vars["password"]

		if findXCAccount(sp.Config, username, password) == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html>
<html>
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>KPTV Guide</title>
  <style>
    body{font-family:Arial,sans-serif;background:#111;color:#eee;margin:0}
    .bar{position:sticky;top:0;z-index:10;background:#1b1b1b;padding:10px;display:flex;gap:8px;align-items:center;flex-wrap:wrap}
    .bar button,.bar input,.bar select{background:#2a2a2a;color:#eee;border:1px solid #444;border-radius:6px;padding:8px}
    .bar input{min-width:220px;flex:1 1 220px}
    .bar select{min-width:140px}
    .bar .spacer{flex:1 1 auto}
    .grid{padding:10px;overflow-x:auto}
    .row{display:grid;grid-template-columns:260px repeat(4,1fr);border-bottom:1px solid #2d2d2d}
    .header{font-weight:700;background:#1c1c1c;position:sticky;top:52px;z-index:9}
    .cell{padding:8px;border-right:1px solid #2d2d2d;min-height:62px}
    .name{font-weight:600}
    .chan{display:flex;gap:8px;align-items:flex-start}
    .icon-wrap{width:28px;height:28px;flex-shrink:0;background:#222;border-radius:4px;display:flex;align-items:center;justify-content:center;overflow:hidden}
    .icon-wrap img{max-width:100%%;max-height:100%%;object-fit:contain;display:block}
    .meta{font-size:12px;color:#aaa;margin-top:3px}
    .prog{font-size:12px;line-height:1.35}
    .prog b{display:block;font-size:13px;color:#fff}
    .nodata{color:#777;font-style:italic}
    .play{margin-top:6px;font-size:12px}
    .hidden{display:none}
    video{width:100%%;max-height:45vh;background:#000}
    .player{position:fixed;right:10px;bottom:10px;width:min(480px,92vw);background:#000;border:1px solid #444;border-radius:8px;overflow:hidden}
    .player-top{display:flex;justify-content:space-between;align-items:center;background:#202020;padding:6px 8px}
    @media (max-width:900px){
      .row{min-width:940px}
      .bar{gap:6px}
      .bar input{min-width:100%%;flex:1 1 100%%}
      .bar select{min-width:calc(50%% - 4px)}
      .player{right:0;left:0;bottom:0;width:100%%;border-radius:10px 10px 0 0;border-left:none;border-right:none}
      video{max-height:38vh}
    }
  </style>
</head>
<body>
  <div class="bar">
    <button id="prev">Prev 4h</button>
    <button id="now">Now</button>
    <button id="next">Next 4h</button>
    <input id="search" placeholder="Search channels/programs">
    <select id="group">
      <option value="">All Groups</option>
    </select>
    <select id="sortField">
      <option value="channel-number">Sort: Channel #</option>
      <option value="name">Sort: Name</option>
      <option value="group-title">Sort: Group</option>
    </select>
    <select id="sortDir">
      <option value="asc">Asc</option>
      <option value="desc">Desc</option>
    </select>
    <span class="spacer"></span>
    <span id="range"></span>
  </div>
  <div class="grid">
    <div id="guide"></div>
  </div>
  <div id="player" class="player hidden">
    <div class="player-top">
      <strong id="player-title">Preview</strong>
      <div style="display:flex;gap:6px;align-items:center">
        <button id="pip-btn" title="Picture in Picture">PiP</button>
        <button id="close-player">Close</button>
      </div>
    </div>
    <video id="video" controls autoplay playsinline></video>
  </div>
  <script src="https://cdn.jsdelivr.net/npm/hls.js@1.5.7/dist/hls.min.js"></script>
  <script src="https://cdn.jsdelivr.net/npm/mpegts.js@1.7.3/dist/mpegts.min.js"></script>
  <script>
    const creds={u:%q,p:%q};
    const guideEl=document.getElementById('guide');
    const searchEl=document.getElementById('search');
    const groupEl=document.getElementById('group');
    const sortFieldEl=document.getElementById('sortField');
    const sortDirEl=document.getElementById('sortDir');
    const rangeEl=document.getElementById('range');
    const video=document.getElementById('video');
    const player=document.getElementById('player');
    const playerTitle=document.getElementById('player-title');
    const pipBtn=document.getElementById('pip-btn');
    let streamPlayer=null;
    let start=new Date(); start.setMinutes(0,0,0);
    let model={channels:[],programs:{}};
    const prefKey='kptv_guide_prefs_'+creds.u;
    let savedPrefs={};
    function loadPrefs(){
      try{
        const raw=localStorage.getItem(prefKey);
        savedPrefs=raw?JSON.parse(raw):{};
        if(typeof savedPrefs.search==='string') searchEl.value=savedPrefs.search;
        if(typeof savedPrefs.sortField==='string') sortFieldEl.value=savedPrefs.sortField;
        if(typeof savedPrefs.sortDir==='string') sortDirEl.value=savedPrefs.sortDir;
      }catch(e){}
    }
    function savePrefs(){
      try{
        localStorage.setItem(prefKey, JSON.stringify({
          search: searchEl.value||'',
          group: groupEl.value||'',
          sortField: sortFieldEl.value||'channel-number',
          sortDir: sortDirEl.value||'asc'
        }));
      }catch(e){}
    }
    function stopPlayer(){
      if(streamPlayer){
        try{streamPlayer.destroy();}catch(e){}
        streamPlayer=null;
      }
      video.pause();
      video.removeAttribute('src');
      video.load();
    }
    async function openPiP(){
      try{
        if(document.pictureInPictureElement){
          await document.exitPictureInPicture();
          return;
        }
        if(document.pictureInPictureEnabled && typeof video.requestPictureInPicture==='function'){
          await video.requestPictureInPicture();
          return;
        }
        if(typeof video.webkitSupportsPresentationMode==='function' &&
           video.webkitSupportsPresentationMode('picture-in-picture') &&
           typeof video.webkitSetPresentationMode==='function'){
          video.webkitSetPresentationMode('picture-in-picture');
          return;
        }
        alert('Picture-in-picture is not supported in this browser.');
      }catch(e){
        alert('Could not enter picture-in-picture. Start playback first and try again.');
      }
    }
    function playStream(url){
      stopPlayer();
      const absUrl=(typeof url==='string'&&url.startsWith('/'))?window.location.origin+url:url;
      const lower=(absUrl||'').toLowerCase();

      if(lower.includes('.m3u8') && window.Hls && Hls.isSupported()){
        const hls=new Hls({enableWorker:true,lowLatencyMode:true});
        hls.attachMedia(video);
        hls.on(Hls.Events.MEDIA_ATTACHED,()=>hls.loadSource(absUrl));
        streamPlayer={destroy:()=>{try{hls.destroy();}catch(e){}}};
        return;
      }
      if((lower.includes('.m3u8') || lower.includes('/hls/')) && video.canPlayType('application/vnd.apple.mpegurl')){
        video.src=absUrl;
        video.load();
        return;
      }
      if(window.mpegts && mpegts.getFeatureList().mseLivePlayback){
        const p=mpegts.createPlayer(
          {type:'mpegts',url:absUrl,isLive:true,cors:true},
          {enableWorker:true,enableStashBuffer:true,autoCleanupSourceBuffer:true}
        );
        p.attachMediaElement(video);
        p.load();
        p.play().catch(()=>{});
        streamPlayer={destroy:()=>{try{p.pause();p.unload();p.detachMediaElement();p.destroy();}catch(e){}}};
        return;
      }
      video.src=absUrl;
      video.load();
    }


    function fmtHour(d){return d.toLocaleTimeString([], {hour:'numeric',minute:'2-digit'});}
    function fmtRange(){
      const end=new Date(start.getTime()+4*60*60*1000);
      rangeEl.textContent=start.toLocaleString()+' - '+end.toLocaleTimeString([], {hour:'numeric',minute:'2-digit'});
    }
    function esc(s){return (s||'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));}
    function channelNumParts(raw){
      const m=String(raw||'').trim().match(/^(\d+)(?:\.(\d+))?$/);
      if(!m) return null;
      return [parseInt(m[1],10), parseInt(m[2]||'0',10)];
    }
    function channelLess(aNum,aName,bNum,bName){
      const a=channelNumParts(aNum), b=channelNumParts(bNum);
      if(a&&b){
        if(a[0]!==b[0]) return a[0]<b[0];
        if(a[1]!==b[1]) return a[1]<b[1];
      }else if(a&&!b){
        return true;
      }else if(!a&&b){
        return false;
      }
      return String(aName||'').toLowerCase()<String(bName||'').toLowerCase();
    }
    function normalizeGroup(v){
      const g=String(v||'').trim();
      return g||'Ungrouped';
    }
    function refreshGroupOptions(channels){
      const current=(typeof savedPrefs.group==='string' && savedPrefs.group) ? savedPrefs.group : (groupEl.value||'');
      const groups=Array.from(new Set((channels||[]).map(c=>normalizeGroup(c.groupTitle)))).sort((a,b)=>a.localeCompare(b));
      groupEl.innerHTML='<option value=\"\">All Groups</option>'+groups.map(g=>'<option value=\"'+esc(g)+'\">'+esc(g)+'</option>').join('');
      if(current && groups.includes(current)){ groupEl.value=current; }
      else { groupEl.value=''; }
      savedPrefs.group=groupEl.value||'';
    }
    function hourBlocks(chPrograms){
      const cells=[];
      for(let i=0;i<4;i++){
        const hs=new Date(start.getTime()+i*3600000), he=new Date(hs.getTime()+3600000);
        const items=(chPrograms||[]).filter(p=>new Date(p.start)<he && new Date(p.stop)>hs);
        if(!items.length){cells.push('<div class="cell nodata">No data</div>');continue;}
        cells.push('<div class="cell">'+items.map(p=>'<div class="prog"><b>'+esc(p.title)+'</b>'+fmtHour(new Date(p.start))+(p.desc?'<div>'+esc(p.desc)+'</div>':'')+'</div>').join('<hr style="border-color:#333">')+'</div>');
      }
      return cells.join('');
    }
    function render(){
      const q=(searchEl.value||'').toLowerCase().trim();
      const selectedGroup=groupEl.value||'';
      const sortField=sortFieldEl.value||'channel-number';
      const sortDir=(sortDirEl.value||'asc').toLowerCase()==='desc'?'desc':'asc';
      const hdr=['<div class="row header"><div class="cell">Channel</div>'];
      for(let i=0;i<4;i++){const h=new Date(start.getTime()+i*3600000);hdr.push('<div class="cell">'+fmtHour(h)+'</div>');}
      hdr.push('</div>');
      const filtered=model.channels.filter(ch=>{
        const groupName=normalizeGroup(ch.groupTitle);
        if(selectedGroup && groupName!==selectedGroup) return false;
        if(!q) return true;
        const p=(model.programs[ch.channelId]||[]).map(x=>((x.title||'')+' '+(x.desc||'')).toLowerCase()).join(' ');
        return (ch.displayName||'').toLowerCase().includes(q)||p.includes(q)||groupName.toLowerCase().includes(q);
      });
      filtered.sort((a,b)=>{
        let less=false, greater=false;
        if(sortField==='name'){
          const av=String(a.displayName||'').toLowerCase(), bv=String(b.displayName||'').toLowerCase();
          less=av<bv; greater=av>bv;
        }else if(sortField==='group-title'){
          const av=normalizeGroup(a.groupTitle).toLowerCase(), bv=normalizeGroup(b.groupTitle).toLowerCase();
          if(av===bv){ less=channelLess(a.channelNumber,a.displayName,b.channelNumber,b.displayName); greater=channelLess(b.channelNumber,b.displayName,a.channelNumber,a.displayName);}
          else { less=av<bv; greater=av>bv; }
        }else{
          less=channelLess(a.channelNumber,a.displayName,b.channelNumber,b.displayName);
          greater=channelLess(b.channelNumber,b.displayName,a.channelNumber,a.displayName);
        }
        return sortDir==='desc' ? greater : less;
      });
      const rows=filtered.map(ch=>{
        const icon = ch.icon ? '<span class="icon-wrap"><img src="'+esc(ch.icon)+'" alt="" loading="lazy"></span>' : '<span class="icon-wrap"></span>';
        const channelMetaParts = [];
        if(ch.channelNumber) channelMetaParts.push(esc(ch.channelNumber));
        if(ch.channelId) channelMetaParts.push(esc(ch.channelId));
        channelMetaParts.push(esc(normalizeGroup(ch.groupTitle)));
        const channelMeta = channelMetaParts.join(' • ');
        const left='<div class="cell"><div class="chan">'+icon+'<div><div class="name">'+esc(ch.displayName)+'</div><div class="meta">'+channelMeta+'</div><button class="play" data-name="'+esc(ch.displayName)+'" data-url="'+esc(ch.streamUrl)+'">Preview</button></div></div></div>';
        return '<div class="row">'+left+hourBlocks(model.programs[ch.channelId])+'</div>';
      }).join('');
      guideEl.innerHTML=hdr.join('')+rows;
    }
    async function load(){
      fmtRange();
      const resp=await fetch('/guide/'+encodeURIComponent(creds.u)+'/'+encodeURIComponent(creds.p)+'/data?start='+encodeURIComponent(start.toISOString()));
      const data=await resp.json();
      model={channels:data.channels||[],programs:data.programs||{}};
      refreshGroupOptions(model.channels);
      render();
    }
    document.getElementById('prev').onclick=()=>{start=new Date(start.getTime()-4*3600000);load();};
    document.getElementById('next').onclick=()=>{start=new Date(start.getTime()+4*3600000);load();};
    document.getElementById('now').onclick=()=>{start=new Date();start.setMinutes(0,0,0);load();};
    searchEl.oninput=()=>{savePrefs();render();};
    groupEl.onchange=()=>{savePrefs();render();};
    sortFieldEl.onchange=()=>{savePrefs();render();};
    sortDirEl.onchange=()=>{savePrefs();render();};
    guideEl.addEventListener('click', (e)=>{
      const btn=e.target.closest('button.play'); if(!btn) return;
      playerTitle.textContent=btn.dataset.name||'Preview';
      playStream(btn.dataset.url);
      player.classList.remove('hidden');
    });
    pipBtn.onclick=()=>openPiP();
    document.getElementById('close-player').onclick=()=>{stopPlayer();player.classList.add('hidden');};
    loadPrefs();
    load().catch(()=>{guideEl.innerHTML='<div class="cell">Failed to load guide data</div>';});
  </script>
</body>
</html>`, username, password)
	}
}

// HandleGuideData returns guide channels and programmes for a 4-hour window.
func HandleGuideData(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		username := vars["username"]
		password := vars["password"]

		account := findXCAccount(sp.Config, username, password)
		if account == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		start := time.Now().UTC().Truncate(time.Hour)
		if raw := strings.TrimSpace(r.URL.Query().Get("start")); raw != "" {
			if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
				start = parsed.UTC()
			}
		}
		end := start.Add(4 * time.Hour)

		accessible := buildGuideAccessMap(sp, account, username, password)

		payload := map[string]interface{}{
			"channels": []guideChannelOut{},
			"programs": map[string][]guideProgrammeOut{},
		}

		var doc guideXMLTV
		if file, _, ok := sp.Cache.GetEPGFile("merged"); ok {
			defer file.Close()
			if err := xml.NewDecoder(file).Decode(&doc); err != nil {
				http.Error(w, "Failed to parse EPG", http.StatusInternalServerError)
				return
			}
		}

		channels := make([]guideChannelOut, 0, len(doc.Channels))
		programs := make(map[string][]guideProgrammeOut, len(doc.Channels))
		channelAccessByID := make(map[string]guideChannelAccess, len(doc.Channels))

		for _, ch := range doc.Channels {
			acc, exists := accessible[strings.ToLower(strings.TrimSpace(ch.ID))]
			if !exists {
				for _, dn := range ch.DisplayNames {
					if candidate, ok := accessible[strings.ToLower(strings.TrimSpace(dn.Value))]; ok {
						acc = candidate
						exists = true
						break
					}
				}
			}
			if !exists {
				continue
			}
			channelAccessByID[strings.ToLower(strings.TrimSpace(ch.ID))] = acc
			if !isGuideEPGSourceAllowed(acc, ch.Source) {
				continue
			}
			displayName := strings.TrimSpace(acc.DisplayName)
			if displayName == "" {
				for _, dn := range ch.DisplayNames {
					if v := strings.TrimSpace(dn.Value); v != "" {
						displayName = v
						break
					}
				}
			}
			if displayName == "" {
				displayName = ch.ID
			}
			icon := strings.TrimSpace(acc.Icon)
			if icon == "" && ch.Icon != nil {
				icon = strings.TrimSpace(ch.Icon.Src)
			}

			channels = append(channels, guideChannelOut{
				ChannelID:   ch.ID,
				DisplayName: displayName,
				ChannelNumber: strings.TrimSpace(acc.ChannelNumber),
				Icon:        icon,
				StreamURL:   acc.StreamURL,
				GroupTitle:  acc.GroupTitle,
				TVGName:     acc.TVGName,
			})
		}

		channels = addChannelsWithoutGuide(channels, accessible)

		sortField := ""
		sortDirection := ""
		if account != nil {
			sortField = strings.TrimSpace(account.M3USortField)
			sortDirection = strings.TrimSpace(account.M3USortDirection)
		}
		sort.Slice(channels, func(i, j int) bool {
			leftSort := guideSortValue(channels[i], sortField)
			rightSort := guideSortValue(channels[j], sortField)
			lessIJ := utils.ChannelSortLess(leftSort, channels[i].DisplayName, rightSort, channels[j].DisplayName)
			lessJI := utils.ChannelSortLess(rightSort, channels[j].DisplayName, leftSort, channels[i].DisplayName)
			if strings.EqualFold(sortDirection, "desc") {
				return lessJI
			}
			return lessIJ
		})

		for _, p := range doc.Programmes {
			id := strings.ToLower(strings.TrimSpace(p.Channel))
			acc, ok := channelAccessByID[id]
			if !ok {
				continue
			}
			if !isGuideEPGSourceAllowed(acc, p.Source) {
				continue
			}

			ps := parseXMLTVTime(p.Start)
			pe := parseXMLTVTime(p.Stop)
			if pe.IsZero() {
				pe = ps.Add(time.Hour)
			}
			if ps.IsZero() || pe.Before(start) || ps.After(end) {
				continue
			}

			programs[p.Channel] = append(programs[p.Channel], guideProgrammeOut{
				Start: ps.Format(time.RFC3339),
				Stop:  pe.Format(time.RFC3339),
				Title: strings.TrimSpace(p.Title.Value),
				Desc:  strings.TrimSpace(p.Desc.Value),
			})
		}

		payload["channels"] = channels
		payload["programs"] = programs
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}
}

// HandleGuideStream proxies stream playback for guide previews.
func HandleGuideStream(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		username := vars["username"]
		password := vars["password"]
		safeName := vars["channel"]

		account := findXCAccount(sp.Config, username, password)
		if account == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		channelName := sp.FindChannelBySafeName(safeName)
		channel, exists := sp.Channels.Load(channelName)
		if !exists {
			http.Error(w, "Channel not found", http.StatusNotFound)
			return
		}
		if !sp.CanAccountAccessChannel(account, channel) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		sp.HandleRestreamingClient(w, r, channel)
	}
}

func buildGuideAccessMap(sp *proxy.StreamProxy, account *config.XCOutputAccount, username, password string) map[string]guideChannelAccess {
	access := make(map[string]guideChannelAccess, 256)
	sp.Channels.Range(func(name string, ch *types.Channel) bool {
		if !accountCanAccessChannel(account, ch) {
			return true
		}
		ch.Mu.RLock()
		if len(ch.Streams) == 0 || ch.Streams[0] == nil {
			ch.Mu.RUnlock()
			return true
		}
		attrs := ch.Streams[0].Attributes
		icon := strings.TrimSpace(attrs["tvg-logo"])
		tvgID := strings.TrimSpace(attrs["tvg-id"])
		channelID := strings.TrimSpace(attrs["channel-id"])
		channelNumber := resolveChannelNumber(attrs)
		ch.Mu.RUnlock()

		safeName := utils.SanitizeChannelName(name)
		streamURL := fmt.Sprintf("/guide/%s/%s/stream/%s", username, password, safeName)
		info := guideChannelAccess{
			DisplayName: name,
			ChannelNumber: channelNumber,
			Icon:        icon,
			StreamURL:   streamURL,
			GroupTitle:  strings.TrimSpace(attrs["group-title"]),
			TVGName:     strings.TrimSpace(attrs["tvg-name"]),
			ChannelID:   channelID,
			AllowedEPGSources: map[string]struct{}{},
		}
		if ch.Streams[0].Source != nil {
			for _, epgName := range ch.Streams[0].Source.EPGSources {
				norm := strings.ToLower(strings.TrimSpace(epgName))
				if norm != "" {
					info.AllowedEPGSources[norm] = struct{}{}
				}
			}
		}

		if tvgID != "" {
			access[strings.ToLower(tvgID)] = info
		}
		if channelID != "" {
			access[strings.ToLower(channelID)] = info
		}
		if channelNumber != "" {
			access[strings.ToLower(channelNumber)] = info
		}
		access[strings.ToLower(name)] = info
		return true
	})
	return access
}

// addChannelsWithoutGuide appends the channels the program guide doesn't know, so the page lists them all.
func addChannelsWithoutGuide(channels []guideChannelOut, accessible map[string]guideChannelAccess) []guideChannelOut {
	listed := make(map[string]bool, len(accessible))
	for _, ch := range channels {
		listed[ch.DisplayName] = true
	}
	// accessible has the same channel under several keys (name, number, guide id)
	for _, acc := range accessible {
		if listed[acc.DisplayName] {
			continue
		}
		listed[acc.DisplayName] = true
		channels = append(channels, guideChannelOut{
			DisplayName:   acc.DisplayName,
			ChannelNumber: acc.ChannelNumber,
			Icon:          acc.Icon,
			StreamURL:     acc.StreamURL,
			GroupTitle:    acc.GroupTitle,
			TVGName:       acc.TVGName,
		})
	}
	return channels
}

func parseXMLTVTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	parts := strings.Fields(raw)
	base := parts[0]
	if len(base) < 14 {
		return time.Time{}
	}
	base = base[:14]
	if len(parts) > 1 {
		if t, err := time.Parse("20060102150405 -0700", base+" "+parts[1]); err == nil {
			return t.UTC()
		}
	}
	if t, err := time.Parse("20060102150405", base); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func isGuideEPGSourceAllowed(acc guideChannelAccess, epgSource string) bool {
	if len(acc.AllowedEPGSources) == 0 {
		return true
	}
	norm := strings.ToLower(strings.TrimSpace(epgSource))
	if norm == "" {
		return false
	}
	_, ok := acc.AllowedEPGSources[norm]
	return ok
}

func resolveChannelNumber(attrs map[string]string) string {
	if attrs == nil {
		return ""
	}
	for _, key := range []string{"channel-number", "tvg-chno", "channel-id"} {
		val := strings.TrimSpace(attrs[key])
		if val != "" {
			return val
		}
	}
	return ""
}

func guideSortValue(ch guideChannelOut, sortField string) string {
	field := strings.ToLower(strings.TrimSpace(sortField))
	switch field {
	case "channel-number":
		return ch.ChannelNumber
	case "tvg-chno":
		return ch.ChannelNumber
	case "channel-id":
		return ch.ChannelID
	case "group-title":
		return ch.GroupTitle
	case "tvg-name":
		return ch.TVGName
	case "name":
		return ch.DisplayName
	default:
		return ch.ChannelNumber
	}
}
