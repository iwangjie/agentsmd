package desk

import (
	"os"
	"path/filepath"
	"strings"

	"agentsmd/internal/project"
	"agentsmd/internal/prompt"
	"agentsmd/internal/store"
)

// doc is one document: its text, the modules it parses into, the settings that
// shaped them, and the compile that keeps it current. A Service holds several
// and shows one, so switching scopes changes what the page draws without
// rebuilding the app's state.
type doc struct {
	store *store.Store
	scope prompt.Scope
	cache *store.Cache
	info  ScopeInfo

	raw        string
	disk       string
	fileExists bool
	modules    []prompt.Module
	options    prompt.Options
	want       string
	// saved is what the last launch remembered about the modules, so a
	// section that exists only in the state file survives into this one.
	saved []prompt.Module

	// compiling guards one pass at a time; queued asks for another pass once
	// it ends.
	compiling bool
	queued    bool
	cancel    func()

	compiledOK  bool
	effective   string
	compileNote string
	message     string
	messageKind string
	lastBackup  string

	// published records the hash of each section as this machine last wrote
	// it, which is what separates a teammate's edit from our own.
	published map[string]string
	// rawHash is the source text as last read or written, so typing does not
	// count as an outside edit.
	rawHash string
	// written is the compiled document as last written, the guard that stops
	// a save from clobbering a change made in git.
	written   string
	foreign   bool
	rawStale  bool
	conflicts []Conflict
	// adopted is true when the document on disk became this machine's source
	// text, which is what happens the first time a repository that already had
	// an AGENTS.md is opened.
	adopted bool
	// migrating is true when the document came from a hand-written file, so the
	// page asks the author where it should live.
	migrating bool
}

func newDoc(st *store.Store, scope prompt.Scope) *doc {
	return &doc{store: st, scope: scope, cache: st.Cache(), info: docInfo(st, scope)}
}

// docInfo describes one document for the switcher. A project's ID is its
// stable identity, which is also what the app remembers as the last scope.
func docInfo(st *store.Store, scope prompt.Scope) ScopeInfo {
	info := ScopeInfo{
		Kind:        scope.Kind,
		Name:        scope.Name,
		Root:        scope.Root,
		Path:        st.Path,
		RawPath:     st.RawPath,
		DisplayPath: displayPath(st.Path),
	}
	if scope.Kind == "global" {
		info.Name = "全局"
		return info
	}
	if dir, err := project.Find(scope.Root); err == nil {
		info.ID = dir.ID
	}
	return info
}

// adopt takes what this machine remembers about the document before its files
// are read.
func (d *doc) adopt(saved store.State) {
	d.options = saved.Options
	d.want = saved.Want
	d.published = saved.Published
	if d.published == nil {
		d.published = map[string]string{}
	}
	d.saved = saved.Organized
}

// load reads both files and re-joins the modules the author switched off, which
// the compiled document no longer holds. It takes this machine's state with it,
// so a reload after a branch switch sees the rewrites that were saved then.
func (d *doc) load() {
	d.adopt(d.store.LoadState())
	// Both of these are judged before any file is created: a repository whose
	// source does not exist yet is either an older layout to settle or a crash
	// to recover, and asking must not decide which.
	migrating := d.needsMigration()
	d.recover()
	d.migrating = migrating
	d.adoptExisting()

	raw, _, err := d.store.ReadRaw()
	if err != nil {
		raw = ""
		d.setMessage("无法读取原文："+err.Error(), "error")
	}
	disk, exists, err := d.store.ReadSource()
	if err != nil {
		d.setMessage("无法读取 "+filepath.Base(d.store.Path)+"："+err.Error(), "error")
	}
	d.raw, d.disk, d.fileExists = raw, disk, exists
	d.rawHash = prompt.Hash(raw)
	d.written = disk

	d.modules = carry(prompt.Parse(raw), d.saved)
	d.adoptManifest()
	d.applyCompiled()
	if d.store.Duplicate != "" {
		d.setMessage("这个仓库有两份 AGENTS.md："+d.reportName()+" 在用，另一份是 "+filepath.Base(filepath.Dir(d.store.Duplicate))+"/AGENTS.md", "warning")
	} else if d.migrating {
		d.setMessage("这个仓库的说明文件还没有决定放在哪，看一眼迁移选项", "info")
	} else if d.adopted {
		d.setMessage("已接手仓库原有的 AGENTS.md，原文另存为 source.md", "success")
	}
}

// needsMigration reports whether this repository still has the older layout: a
// document an author wrote by hand, with no source file and no record beside
// it. The app adopts such a file as a source on open; that is the moment its
// role changes from something the author edits to something the app generates,
// and the author should decide where it lives.
//
// The source is checked on disk rather than through ReadRaw, which seeds a
// source from the document: asking the question must not answer it.
func (d *doc) needsMigration() bool {
	if d.store.ManifestPath == "" || d.info.Kind != "project" {
		return false
	}
	if _, err := os.Stat(d.store.RawPath); err == nil {
		return false
	}
	if _, ok, _ := d.store.ReadManifest(); ok {
		return false
	}
	text, exists, err := d.store.ReadSource()
	return err == nil && exists && strings.TrimSpace(text) != ""
}

// Migrate moves the document to the place the author chose and archives the
// file they wrote, so a repository without version control can still get its
// old text back. "root" keeps the document where the format puts it; "nested"
// moves it under .agents, beside the source. Choosing nested deletes the root
// file, which is the point of choosing it, so the archive is written first.
func (d *doc) Migrate(location string) {
	if d.store.ManifestPath == "" || d.info.Kind != "project" {
		return
	}
	text := d.raw
	if strings.TrimSpace(text) == "" {
		if kept, exists, err := d.store.ReadSource(); err == nil && exists {
			text = kept
		}
	}

	if archived, err := d.store.Archive(text); err != nil {
		d.setMessage("存档失败，未迁移："+err.Error(), "error")
		return
	} else if archived != "" {
		d.lastBackup = filepath.Base(archived)
	}

	want := store.DocumentRoot
	if location == store.DocumentNested {
		want = store.DocumentNested
	}
	if err := d.store.Relocate(want); err != nil {
		d.setMessage("迁移失败："+err.Error(), "error")
		return
	}
	d.store.Duplicate = ""
	if err := d.store.WriteRaw(text); err != nil {
		d.setMessage("写入原文失败："+err.Error(), "error")
		return
	}
	d.rawHash = prompt.Hash(text)

	// The document is written again where it now lives, and the record carries
	// the choice so every clone edits the same file. What the move left behind
	// counts as the app's own text, so the write below may replace it and the
	// page will not report it as someone else's edit.
	if moved, exists, err := d.store.ReadSource(); err == nil {
		d.disk, d.written, d.fileExists, d.foreign = moved, moved, exists, false
	}
	d.writeCompiled()
	if written, exists, err := d.store.ReadSource(); err == nil {
		d.disk, d.written, d.fileExists = written, written, exists
	}
	d.info = docInfo(d.store, d.scope)
	d.commit()
	d.migrating = false
	if want == store.DocumentNested {
		d.setMessage("已迁移：成品移到 "+d.reportName()+"，原文是 source.md，旧文本存进了本机备份", "success")
	} else {
		d.setMessage("已就位：成品是 "+d.reportName()+"，原文是 source.md，旧文本存进了本机备份", "success")
	}
}

// reportName is the document's path as the author reads it: relative to the
// repository root for a project, absolute for the global file.
func (d *doc) reportName() string {
	if d.scope.Root != "" {
		if rel, err := filepath.Rel(d.scope.Root, d.store.Path); err == nil {
			return rel
		}
	}
	return d.store.Path
}

// adoptExisting turns a repository's own AGENTS.md into this document's source
// text. A team that already wrote the file the format is named after must not
// be handed a second, empty one: the first open takes their text as the draft,
// so editing it here rewrites that same file.
func (d *doc) adoptExisting() {
	if d.store.ManifestPath == "" {
		return
	}
	if _, ok, err := d.store.ReadRaw(); err != nil || ok {
		return
	}
	text, exists, err := d.store.ReadSource()
	if err != nil || !exists || strings.TrimSpace(text) == "" {
		return
	}
	if err := d.store.WriteRaw(text); err != nil {
		return
	}
	d.adopted = true
}

// carry restores what is known about each module onto a fresh parse of the
// text: its switch and its rewrite. A module that no longer exists in the text
// is kept when it was switched off, so turning a section off and deleting its
// words does not bring it back on.
func carry(modules []prompt.Module, known []prompt.Module) []prompt.Module {
	before := make(map[string]prompt.Module, len(known))
	for _, m := range known {
		before[m.ID] = m
	}
	present := make(map[string]bool, len(modules))
	for i := range modules {
		present[modules[i].ID] = true
		was, ok := before[modules[i].ID]
		if !ok {
			continue
		}
		if strings.TrimSpace(was.Organized) != "" && was.OrganizedHash == modules[i].SourceHash {
			modules[i].Organized = was.Organized
			modules[i].OrganizedHash = was.OrganizedHash
			modules[i].OrganizedTitle = was.OrganizedTitle
		}
		if !was.Enabled {
			modules[i].Enabled = false
		}
	}
	for _, was := range known {
		if present[was.ID] || was.Enabled {
			continue
		}
		was.Enabled = false
		modules = append(modules, was)
	}
	return modules
}

// mergeRewrites carries each module's rewrite across a re-parse, keeping only
// answers that still belong to the text they were made from.
func (d *doc) mergeRewrites(modules []prompt.Module) {
	d.modules = carry(modules, d.modules)
}

// adoptManifest applies what the team committed. A section the repository
// already published is taken as published here too, so a fresh clone shows the
// document it pushed instead of spending model calls to reproduce it.
func (d *doc) adoptManifest() {
	m, ok, err := d.store.ReadManifest()
	if err != nil || !ok {
		return
	}
	d.options = m.Options
	byID := make(map[string]store.Section, len(m.Sections))
	for _, s := range m.Sections {
		byID[s.ID] = s
		// The committed record is the baseline every clone shares: the hash of
		// the text this section had in the document when the decision landed.
		d.published[s.ID] = s.PublishedHash
	}
	for i := range d.modules {
		section, known := byID[d.modules[i].ID]
		if !known {
			continue
		}
		d.modules[i].Enabled = section.Enabled
	}
	d.adoptFromDisk(byID)
	d.findConflicts(byID)
}

// adoptFromDisk takes the text already in the compiled document for every
// section the team actually published at this exact source. It is what makes a
// clone start from the reviewed version instead of asking the model to
// reproduce it.
//
// A record without a published hash describes a source that was never
// compiled: the document on disk then holds the author's own words, and
// adopting them would present untranslated text as the finished result.
func (d *doc) adoptFromDisk(byID map[string]store.Section) {
	if strings.TrimSpace(d.disk) == "" {
		return
	}
	byTitle := map[string]prompt.Module{}
	for _, m := range prompt.Parse(d.disk) {
		byTitle[strings.ToLower(strings.TrimSpace(m.Title))] = m
	}
	for i := range d.modules {
		section, known := byID[d.modules[i].ID]
		if !known || section.SourceHash != d.modules[i].SourceHash || section.PublishedHash == "" {
			continue
		}
		was, ok := byTitle[strings.ToLower(strings.TrimSpace(section.Title))]
		if !ok || strings.TrimSpace(was.Body) == "" {
			continue
		}
		diskHash := prompt.Hash(strings.TrimSpace(was.Body))
		if diskHash != section.PublishedHash {
			continue
		}
		d.modules[i].Organized = strings.TrimSpace(was.Body)
		d.modules[i].OrganizedHash = d.modules[i].SourceHash
		d.modules[i].OrganizedTitle = was.Title
		d.published[d.modules[i].ID] = diskHash
	}
}

// findConflicts reports sections that moved on both sides: the author edited
// the section's words here, and the document on disk no longer holds the text
// the team committed. A section only one side changed is not a conflict, and
// neither is a section that was never published.
func (d *doc) findConflicts(byID map[string]store.Section) {
	if strings.TrimSpace(d.disk) == "" {
		return
	}
	byTitle := map[string]prompt.Module{}
	for _, m := range prompt.Parse(d.disk) {
		byTitle[strings.ToLower(strings.TrimSpace(m.Title))] = m
	}
	d.conflicts = nil
	for i := range d.modules {
		section, known := byID[d.modules[i].ID]
		if !known || section.SourceHash == d.modules[i].SourceHash || section.PublishedHash == "" {
			continue
		}
		was, ok := byTitle[strings.ToLower(strings.TrimSpace(section.Title))]
		if !ok {
			continue
		}
		diskHash := prompt.Hash(strings.TrimSpace(was.Body))
		if diskHash == section.PublishedHash {
			// The document still holds what the team committed; only this
			// machine moved.
			continue
		}
		d.conflicts = append(d.conflicts, Conflict{
			ID:      d.modules[i].ID,
			Title:   section.Title,
			Heading: strings.TrimSpace(was.Title),
			Mine:    prompt.Organized(d.modules[i]),
			Disk:    strings.TrimSpace(was.Body),
		})
	}
}

// recover restores the source text from its mirror when a crash or a bad write
// left it missing or empty. The mirror lives in this machine's state directory,
// so it never lands in the repository.
func (d *doc) recover() {
	raw, exists, err := d.store.ReadRaw()
	if err != nil || (exists && strings.TrimSpace(raw) != "") {
		return
	}
	mirror, ok, err := d.store.ReadMirror()
	if err != nil || !ok || strings.TrimSpace(mirror) == "" {
		return
	}
	_ = d.store.WriteRaw(mirror)
	d.setMessage("已从备份副本恢复原文", "warning")
}

// inputs is everything a single module's rewrite is made from. A rewrite whose
// inputs moved is not reused for the text that replaced them. The scope's
// instruction is part of the key: a global and a project document describe
// different files even when their text is identical.
func (d *doc) inputs(m prompt.Module) string {
	return "scoped\x00" + d.scope.Kind + "\x00" + d.scope.Root + "\x00" +
		m.SourceHash + "\x00" + d.options.Key() + "\x00" + strings.TrimSpace(d.want)
}

// applyCompiled derives Effective: the enabled modules as the model last
// rewrote them, falling back to the author's own text section by section. A
// module keeps its rewrite only while that rewrite was made from its current
// text, so the right side always describes what is on the left.
//
// compiledOK is true only when every enabled section carries a rewrite made
// from its current text. One translated section beside eight untouched ones is
// exactly the mixed document this app exists to prevent, so it must not be
// reported as finished.
func (d *doc) applyCompiled() {
	d.effective = prompt.Effective(d.modules)
	d.compiledOK = false
	any := false
	missing := false
	for _, m := range d.modules {
		if !m.Enabled || strings.TrimSpace(m.Body) == "" {
			continue
		}
		any = true
		if strings.TrimSpace(m.Organized) == "" || m.OrganizedHash != m.SourceHash || prompt.Stale(m) {
			missing = true
			break
		}
	}
	d.compiledOK = any && !missing
}

// setRaw stores the author's text and re-parses it.
func (d *doc) setRaw(text string) {
	d.modules = carry(prompt.Parse(text), d.modules)
	d.raw = text
	d.rawStale = false
	d.applyCompiled()
	if err := d.store.WriteRaw(text); err != nil {
		d.setMessage("保存原文失败："+err.Error(), "error")
	} else {
		d.rawHash = prompt.Hash(text)
	}
	d.persist()
}

// toggle switches one module.
func (d *doc) toggle(id string) {
	for i := range d.modules {
		if d.modules[i].ID == id {
			d.modules[i].Enabled = !d.modules[i].Enabled
			break
		}
	}
	d.applyCompiled()
	d.persist()
	d.setMessage("", "")
	d.writeCompiled()
}

// setAll switches every module at once.
func (d *doc) setAll(enabled bool) {
	for i := range d.modules {
		d.modules[i].Enabled = enabled
	}
	d.applyCompiled()
	d.persist()
	d.writeCompiled()
}

// addModule appends a module and writes the result.
func (d *doc) addModule(title string) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "新模块"
	}
	d.raw = strings.TrimRight(d.raw, "\n")
	if d.raw != "" {
		d.raw += "\n\n"
	}
	d.raw += "## " + title + "\n"
	d.reparse()
	d.writeRaw()
	d.writeCompiled()
	d.setMessage("已新增「"+title+"」，写入 "+filepath.Base(d.store.Path), "success")
}

// rename retitles a module in the raw text and writes the result.
func (d *doc) rename(id, title string) {
	title = strings.TrimSpace(title)
	if title == "" {
		return
	}
	for _, m := range d.modules {
		if m.ID != id {
			continue
		}
		old := "#" + strings.Repeat("#", m.Level-1) + " " + m.Title
		if m.Title == "" {
			// The preamble has no heading to retitle; it becomes a module.
			d.raw = "## " + title + "\n" + d.raw
		} else {
			next := "#" + strings.Repeat("#", m.Level-1) + " " + title
			d.raw = strings.Replace(d.raw, old, next, 1)
		}
		d.reparse()
		d.writeRaw()
		d.writeCompiled()
		d.setMessage("已重命名为「"+title+"」", "success")
		return
	}
}

// delete removes a module, heading and body, from the raw text.
func (d *doc) delete(id string) {
	for i, m := range d.modules {
		if m.ID != id {
			continue
		}
		d.raw = removeModule(d.raw, m)
		d.modules = append(d.modules[:i], d.modules[i+1:]...)
		d.reparse()
		d.writeRaw()
		d.writeCompiled()
		d.setMessage("已删除「"+m.Title+"」", "success")
		return
	}
}

// resolve settles one conflicting section with the author's choice. Choosing
// the repository's version leaves the file alone with that section's text taken
// into this document; choosing "mine" publishes this section over the file,
// without rewriting the sections a teammate did not touch.
func (d *doc) resolve(id, choice string) {
	var mine Conflict
	for _, c := range d.conflicts {
		if c.ID == id {
			mine = c
			break
		}
	}
	d.conflicts = withoutConflict(d.conflicts, id)
	for i := range d.modules {
		if d.modules[i].ID != id {
			continue
		}
		switch choice {
		case "disk":
			d.modules[i].Organized = mine.Disk
			d.modules[i].OrganizedHash = d.modules[i].SourceHash
			d.modules[i].OrganizedTitle = mine.Heading
			d.published[id] = prompt.Hash(mine.Disk)
			// The file already holds this text, so only the record changes.
			d.disk = prompt.ReplaceSection(d.disk, mine.Heading, mine.Heading, mine.Disk)
			d.written = d.disk
		default:
			text := prompt.Organized(d.modules[i])
			heading := prompt.OrganizedHeading(d.modules[i])
			d.disk = prompt.ReplaceSection(d.disk, mine.Heading, heading, text)
			d.written = d.disk
			d.published[id] = prompt.Hash(text)
			if err := d.store.Write(d.disk); err != nil {
				d.setMessage("写入失败："+err.Error(), "error")
			}
		}
		break
	}
	d.foreign = false
	d.applyCompiled()
	d.persist()
	d.commit()
}

func withoutConflict(list []Conflict, id string) []Conflict {
	out := list[:0:0]
	for _, c := range list {
		if c.ID != id {
			out = append(out, c)
		}
	}
	return out
}

// reparse re-reads the modules from the raw text, keeping the switches the
// author set on modules that still exist and the rewrites that still belong to
// their text.
func (d *doc) reparse() {
	d.modules = carry(prompt.Parse(d.raw), d.modules)
	d.applyCompiled()
	d.persist()
}

// foreignNow reports whether the compiled document changed since the app wrote
// it: a branch switch, a rebase, or a teammate's editor.
func (d *doc) foreignNow() bool {
	text, _, err := d.store.ReadSource()
	if err != nil {
		return false
	}
	return text != d.written
}

// sourceNow reports whether the source text changed on disk under the app.
func (d *doc) sourceNow() bool {
	text, exists, err := d.store.ReadRaw()
	if err != nil {
		return false
	}
	if !exists {
		return strings.TrimSpace(d.raw) != ""
	}
	return prompt.Hash(text) != d.rawHash
}

// writeCompiled produces the compiled document, backing up the version it
// replaces. It refuses to write over text the app did not put there: a project
// document lives in git, where branches, rebases and teammates move it.
func (d *doc) writeCompiled() bool {
	doc := prompt.Effective(d.modules)
	if d.foreignNow() {
		if d.scope.Kind != "global" {
			// A project document belongs to the team: a branch switch, a
			// rebase or a teammate's commit is not ours to overwrite.
			d.foreign = true
			return false
		}
		// The global document belongs to this machine alone, so a change here
		// is the author's own edit: it becomes the base this write starts
		// from instead of being refused.
		text, _, err := d.store.ReadSource()
		if err != nil {
			d.foreign = true
			return false
		}
		d.disk, d.written = text, text
	}
	if prompt.Normalize(doc) == prompt.Normalize(d.disk) {
		return false
	}

	backup, err := d.store.Backup()
	if err != nil {
		d.setMessage("备份失败，未写入："+err.Error(), "error")
		return false
	}
	if err := d.store.Write(doc); err != nil {
		d.setMessage("写入失败，原文件未改动："+err.Error(), "error")
		return false
	}
	if backup != "" {
		d.lastBackup = filepath.Base(backup)
	}
	d.disk, d.written, d.foreign = doc, doc, false
	d.fileExists = true
	d.recordPublished()
	d.commit()
	return true
}

// recordPublished remembers the hash of every section this machine just wrote,
// which is how the next launch tells a teammate's edit from our own.
func (d *doc) recordPublished() {
	for _, m := range d.modules {
		if !m.Enabled {
			continue
		}
		d.published[m.ID] = prompt.Hash(strings.TrimSpace(prompt.Organized(m)))
	}
}

func (d *doc) writeRaw() {
	if err := d.store.WriteRaw(d.raw); err != nil {
		d.setMessage("保存原文失败："+err.Error(), "error")
		return
	}
	d.rawHash = prompt.Hash(d.raw)
	d.rawStale = false
}

// reload reads both files again, dropping unsaved edits.
func (d *doc) reload() {
	d.conflicts = nil
	d.load()
}

// restore puts a backup of the compiled document back on disk.
func (d *doc) restore(name string) {
	text, err := d.store.ReadBackup(name)
	if err != nil {
		d.setMessage("读取备份失败："+err.Error(), "error")
		return
	}
	if backup, err := d.store.Backup(); err != nil {
		d.setMessage("备份当前版本失败："+err.Error(), "error")
		return
	} else if backup != "" {
		d.lastBackup = filepath.Base(backup)
	}
	if err := d.store.Write(text); err != nil {
		d.setMessage("写入失败："+err.Error(), "error")
		return
	}
	d.disk, d.written, d.foreign = text, text, false
	d.fileExists = true
	d.commit()
	d.setMessage("已恢复备份 "+name, "success")
}

// refresh re-reads what the files say without touching the text on screen.
func (d *doc) refresh() {
	d.foreign = d.foreignNow()
	d.rawStale = d.sourceNow()
}

// persist writes what this machine remembers: rewrites, switches and the
// expectation. The team's record is written separately, when a decision lands,
// so typing never churns a committed file.
func (d *doc) persist() {
	st := store.State{Options: d.options, Model: "", Want: d.want, Published: d.published}
	for _, m := range d.modules {
		if !m.Enabled {
			m.Enabled = false
			st.Disabled = append(st.Disabled, m)
		}
		if strings.TrimSpace(m.Organized) != "" {
			st.Organized = append(st.Organized, m)
		}
	}
	_ = d.store.SaveState(st)
}

// commit records the team's decisions beside the source: which sections are
// published, under which heading, and from which text. It is called when a
// decision lands, never while the author types.
func (d *doc) commit() {
	if d.store.ManifestPath == "" {
		return
	}
	manifest := store.Manifest{Version: 1, Options: d.options, Document: d.store.Location}
	for _, m := range d.modules {
		published := ""
		if strings.TrimSpace(m.Organized) != "" && m.OrganizedHash == m.SourceHash {
			published = prompt.Hash(strings.TrimSpace(m.Organized))
		}
		manifest.Sections = append(manifest.Sections, store.Section{
			ID:            m.ID,
			Title:         prompt.OrganizedHeading(m),
			SourceHash:    m.SourceHash,
			PublishedHash: published,
			Enabled:       m.Enabled,
		})
	}
	_ = d.store.WriteManifest(manifest)
}

// hasStale reports whether any module still needs the model.
func (d *doc) hasStale() bool {
	for _, m := range d.modules {
		if prompt.Stale(m) {
			return true
		}
	}
	return false
}

// stopCompile cancels a pass in flight and forgets the queue behind it.
func (d *doc) stopCompile() {
	if d.cancel != nil {
		d.cancel()
	}
	d.queued = false
}

func (d *doc) setMessage(text, kind string) {
	d.message, d.messageKind = text, kind
}
