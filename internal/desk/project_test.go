package desk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentsmd/internal/project"
	"agentsmd/internal/prompt"
	"agentsmd/internal/store"
)

// newProject makes a repository with an origin, the way a teammate clones one,
// and returns its root.
func newProject(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "shop")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = git@github.com:acme/shop.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"
	if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func newProjectService(t *testing.T) (*Service, string) {
	t.Helper()
	root := newProject(t)
	s := newService(t, "")
	snap := s.OpenPath(root)
	if snap.Scope.Kind != "project" {
		t.Fatalf("scope = %+v", snap.Scope)
	}
	return s, root
}

// A project keeps what a team reviews in the repository and nothing else: one
// document for agents, a source beside it, and the decisions that made it.
func TestProjectLayoutIsCommitted(t *testing.T) {
	s, root := newProjectService(t)
	s.SetRaw("## 测试\n- 用 `bun test`。\n")
	s.Apply()

	for _, path := range []string{
		docPath(t, root),
		filepath.Join(root, ".agents", "configs", "agentsmd", "source.md"),
		filepath.Join(root, ".agents", "configs", "agentsmd", "state.json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("missing %s: %v", path, err)
		}
	}

	// Machine state stays out of the repository: opening a project must not
	// scatter rewrites and backups through a checkout.
	entries, err := os.ReadDir(filepath.Join(root, ".agents", "configs", "agentsmd"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "source.md" && e.Name() != "state.json" {
			t.Fatalf("unexpected file in the repository: %s", e.Name())
		}
	}
}

// A fresh clone has the source and the compiled document but no rewrites on
// this machine. The team's published text is adopted as is, so opening it asks
// the model nothing and writes no diff of its own.
func TestFreshCloneAdoptsPublishedSections(t *testing.T) {
	repo := filepath.Dir(newProject(t))
	root := filepath.Join(repo, "shop")
	dir := filepath.Join(root, ".agents", "configs", "agentsmd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := "## 测试\n- 用 `bun test`。\n"
	published := "## Testing\n- Run `bun test`.\n"
	write(t, filepath.Join(dir, "source.md"), source)
	write(t, docPath(t, root), published)
	module := prompt.Parse(source)[0]
	manifest := store.Manifest{
		Version: 1,
		Options: prompt.DefaultOptions(),
		Sections: []store.Section{{
			ID:            module.ID,
			Title:         "Testing",
			SourceHash:    module.SourceHash,
			PublishedHash: prompt.Hash("- Run `bun test`."),
			Enabled:       true,
		}},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "state.json"), string(data))

	s := newService(t, "")
	var calls int64
	s.engine = blockedEngine(t, &calls)
	s.mu.Lock()
	s.model = "test"
	s.mu.Unlock()
	snap := s.OpenPath(root)

	if !strings.Contains(snap.Effective, "Run `bun test`") {
		t.Fatalf("published text not adopted: %q", snap.Effective)
	}
	if snap.Compiled == false {
		t.Fatal("an adopted section reported as uncompiled")
	}
	s.Compile(t.Context())
	if got := atomic.LoadInt64(&calls); got != 0 {
		t.Fatalf("a clone spent %d model calls", got)
	}
}

// The compiled document lives in git. A change there that the app did not make
// belongs to a branch switch or a teammate, so the next save refuses instead of
// overwriting it.
func TestProjectWriteRefusesForeignChange(t *testing.T) {
	s, root := newProjectService(t)
	s.SetRaw("## 测试\n- 用 `bun test`。\n")

	target := docPath(t, root)
	write(t, target, "## Testing\n- Rewritten by a teammate.\n")

	snap := s.SetAll(false)
	if !snap.Foreign {
		t.Fatal("a second-hand edit was not noticed")
	}
	onDisk, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "bun test") {
		t.Fatalf("the app wrote over the teammate's text: %s", onDisk)
	}
}

// The global document belongs to this machine, so a change elsewhere is the
// author's own edit and is picked up rather than refused.
func TestGlobalWriteTakesItsOwnChange(t *testing.T) {
	s := newService(t, "")
	s.SetRaw("## A\n- one\n")

	s.mu.Lock()
	target := s.global.store.Path
	s.mu.Unlock()
	write(t, target, "## A\n- edited elsewhere\n")

	snap := s.SetAll(true)
	if snap.Foreign {
		t.Fatal("global file reported as foreign")
	}
	onDisk, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(onDisk), "- one") {
		t.Fatalf("the app did not publish over its own machine's edit: %s", onDisk)
	}
}

// Two checkouts of one repository share their drafts, rewrites and backups:
// the identity travels with the origin URL, not with the folder.
func TestProjectIdentityFollowsTheRemote(t *testing.T) {
	first := newProject(t)
	second := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(filepath.Join(second, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := "[remote \"origin\"]\n\turl = https://github.com/acme/shop\n"
	write(t, filepath.Join(second, ".git", "config"), config)

	a, err := project.Find(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := project.Find(second)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID {
		t.Fatalf("one repository, two identities: %s and %s", a.ID, b.ID)
	}
}

// A subdirectory belongs to its repository: opening src/ edits the root's
// document rather than making a second one.
func TestFindWalksUpToTheRepositoryRoot(t *testing.T) {
	root := newProject(t)
	deep := filepath.Join(root, "src", "ui")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := project.Find(deep)
	if err != nil {
		t.Fatal(err)
	}
	if dir.Root != root {
		t.Fatalf("root = %q, want %q", dir.Root, root)
	}
}

// Switching documents stops the compile the old one had in flight and shows the
// other document's files.
func TestSwitchingScopes(t *testing.T) {
	s := newService(t, "")
	s.SetRaw("## 全局\n- 用中文。\n")
	snap := s.OpenPath(newProject(t))
	if snap.Scope.Kind != "project" {
		t.Fatalf("scope = %+v", snap.Scope)
	}
	if len(snap.Scopes) != 2 || snap.Scopes[0].Kind != "global" {
		t.Fatalf("scopes = %+v", snap.Scopes)
	}

	snap = s.UseGlobal()
	if snap.Scope.Kind != "global" {
		t.Fatalf("did not return to the global document: %+v", snap.Scope)
	}
	if !strings.Contains(snap.Raw, "用中文") {
		t.Fatalf("global text lost: %q", snap.Raw)
	}
	if snap.Merged != "" {
		t.Fatalf("global scope has a merged preview: %q", snap.Merged)
	}
}

// The preview of what an agent in a project reads is the global document and
// then the project's own, in that order.
func TestMergedPreviewPutsGlobalFirst(t *testing.T) {
	s := newService(t, "")
	s.SetRaw("## Global\n- Answer in Chinese.\n")
	snap := s.OpenPath(newProject(t))
	s.SetRaw("## 项目\n- 用 `bun test`。\n")
	snap = s.Snapshot()

	global := strings.Index(snap.Merged, "Answer in Chinese")
	own := strings.Index(snap.Merged, "bun test")
	if global < 0 || own < 0 {
		t.Fatalf("merged preview = %q", snap.Merged)
	}
	if global > own {
		t.Fatalf("project text came before the global one: %q", snap.Merged)
	}
}

// A project is remembered so the next launch reopens it, and a folder that is
// gone is dropped instead of crashing the launch.
func TestRememberedProjectsReopen(t *testing.T) {
	s, root := newProjectService(t)
	target, err := project.Find(root)
	if err != nil {
		t.Fatal(err)
	}

	again, err := New(s.global.store.Path, s.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.projects[target.ID]; !ok {
		t.Fatalf("project not reopened: %+v", again.settings.Recent)
	}

	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	after, err := New(s.global.store.Path, s.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := after.projects[target.ID]; ok {
		t.Fatal("a deleted folder was reopened")
	}
	if len(after.settings.Recent) != 0 {
		t.Fatalf("deleted folder kept: %+v", after.settings.Recent)
	}
}

// The instruction and the cache key follow the scope: a project's answer is
// never reused for the global document's identical text.
func TestCacheKeyFollowsTheScope(t *testing.T) {
	s := newService(t, "")
	s.SetRaw("## 测试\n- 用 `bun test`。\n")

	s.mu.Lock()
	globalKey := s.global.inputs(s.global.modules[0])
	s.mu.Unlock()

	s.OpenPath(newProject(t))
	s.SetRaw("## 测试\n- 用 `bun test`。\n")
	s.mu.Lock()
	projectKey := s.active.inputs(s.active.modules[0])
	s.mu.Unlock()

	if globalKey == projectKey {
		t.Fatal("two scopes share one cache key")
	}
}

// Turning a section off in a project is a decision the team commits, so it
// travels with the source.
func TestSwitchesAreCommitted(t *testing.T) {
	s, root := newProjectService(t)
	s.SetRaw("## 测试\n- 用 `bun test`。\n\n## 历史\n- 早就定了。\n")

	s.mu.Lock()
	target := s.active.modules[1].ID
	s.mu.Unlock()
	s.ToggleModule(target)

	m, found, err := readManifest(t, root)
	if err != nil || !found {
		t.Fatalf("manifest: found=%v err=%v", found, err)
	}
	if m.Sections[1].Enabled {
		t.Fatalf("the switch was not committed: %+v", m.Sections)
	}
}

// publishTest compiles the document for real, which is the point at which the
// team's record starts carrying published hashes. A conflict can only exist
// between two published versions, so a test about conflicts needs a compile.
func publishTest(t *testing.T, s *Service) {
	t.Helper()
	var calls int64
	s.engine = blockedEngine(t, &calls)
	s.mu.Lock()
	s.model = "test"
	s.mu.Unlock()
	snap := s.Compile(t.Context())
	if snap.Compiling {
		t.Fatal("compile did not finish")
	}
	for _, m := range snap.Modules {
		if prompt.Stale(m) {
			t.Fatalf("section %q was not published", m.ID)
		}
	}
}

// readManifest is the test's own reader, so the assertion does not depend on
// the store's account of what it just wrote.
func readManifest(t *testing.T, root string) (store.Manifest, bool, error) {
	t.Helper()
	st, err := store.NewProject(root, t.TempDir())
	if err != nil {
		return store.Manifest{}, false, err
	}
	return st.ReadManifest()
}

// A section edited here while a teammate changed the same section in the
// repository is a conflict; the author chooses, and the choice is published
// without rewriting the sections nobody touched.
func TestConflictingSectionIsOfferedBothVersions(t *testing.T) {
	s, root := newProjectService(t)
	s.SetRaw("## 测试\n- 用 `bun test`。\n\n## 发布\n- 手动发版。\n")
	publishTest(t, s)

	// A teammate commits a different wording for the first section while this
	// machine edits the same section.
	target := docPath(t, root)
	write(t, target, `## 测试
- 用 `+"`bun test --watch`"+`。

## 发布
- 手动发版。
`)
	s.SetRaw("## 测试\n- 用 `bun test`，每次提交前跑。\n\n## 发布\n- 手动发版。\n")
	// SetRaw keeps the edit in memory; the disk holds it after the debounce.
	s.mu.Lock()
	if err := s.active.store.WriteRaw(s.active.raw); err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	s.mu.Unlock()

	snap := s.Reload()
	if len(snap.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v", snap.Conflicts)
	}
	got := snap.Conflicts[0]
	if !strings.Contains(got.Disk, "--watch") {
		t.Fatalf("repository version missing: %+v", got)
	}
	if !strings.Contains(got.Mine, "每次提交前跑") {
		t.Fatalf("this machine's version missing: %+v", got)
	}

	snap = s.ResolveConflict(got.ID, "disk")
	if len(snap.Conflicts) != 0 {
		t.Fatalf("conflict not settled: %+v", snap.Conflicts)
	}
	if !strings.Contains(snap.Effective, "--watch") {
		t.Fatalf("the chosen version is not what agents read: %q", snap.Effective)
	}
	onDisk, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(onDisk), "手动发版") {
		t.Fatalf("an untouched section was lost: %s", onDisk)
	}
}

// Choosing this machine's version publishes that one section over the
// repository's text and leaves the rest of the file as the teammate left it.
func TestResolvingWithMineKeepsOtherSections(t *testing.T) {
	s, root := newProjectService(t)
	s.SetRaw("## 测试\n- 用 `bun test`。\n")
	s.mu.Lock()
	s.active.modules[0] = prompt.Organize(s.active.modules[0], "## Testing\n- Run `bun test`.\n")
	s.active.applyCompiled()
	s.active.persist()
	s.mu.Unlock()
	s.Apply()

	target := docPath(t, root)
	write(t, target, "## Testing\n- Run `bun test --watch`.\n")

	// This machine's own edit gives the conflict a second side.
	s.SetRaw("## 测试\n- 用 `bun test`，先跑一遍。\n")
	snap := s.Reload()
	if len(snap.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v", snap.Conflicts)
	}
	snap = s.ResolveConflict(snap.Conflicts[0].ID, "mine")

	onDisk, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "--watch") {
		t.Fatalf("the teammate's wording survived a mine choice: %s", onDisk)
	}
}

// docPath is the file the app treats as a repository's document, resolved the
// way opening the project resolves it.
// A repository that already has a root AGENTS.md keeps it. Opening the project
// edits that file: no second document appears beside it, and the text that was
// there becomes the draft.
func TestExistingRootDocumentIsAdopted(t *testing.T) {
	root := newProject(t)
	existing := "## 已有规则\n- 别再来一份。\n"
	write(t, filepath.Join(root, "AGENTS.md"), existing)

	s := newService(t, "")
	snap := s.OpenPath(root)

	if snap.Path != filepath.Join(root, "AGENTS.md") {
		t.Fatalf("document = %q", snap.Path)
	}
	if snap.Raw != existing {
		t.Fatalf("existing text not adopted: %q", snap.Raw)
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "AGENTS.md")); err == nil {
		t.Fatal("a second document was created beside the existing one")
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "configs", "agentsmd", "source.md")); err != nil {
		t.Fatalf("the source was not kept: %v", err)
	}

	// Editing it here writes the file the repository already had.
	snap = s.SetRaw("## 已有规则\n- 改过了。\n")
	s.Apply()
	onDisk, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(onDisk), "改过了") {
		t.Fatalf("the repository's own file was not the one written: %s", onDisk)
	}
}

// A repository that keeps its document in .agents keeps it there: the existing
// layout is respected rather than replaced.
func TestExistingNestedDocumentIsKept(t *testing.T) {
	root := newProject(t)
	write(t, filepath.Join(root, ".agents", "AGENTS.md"), "## 项目\n- 用 `.agents`。\n")

	s := newService(t, "")
	snap := s.OpenPath(root)

	if snap.Path != filepath.Join(root, ".agents", "AGENTS.md") {
		t.Fatalf("document = %q", snap.Path)
	}
	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); err == nil {
		t.Fatal("a root document was created beside the existing nested one")
	}
}

// Two documents in one repository is a state the app reports rather than
// silently picking one: the newer is edited, the other is named so the author
// can remove it.
func TestTwoDocumentsAreReported(t *testing.T) {
	root := newProject(t)
	write(t, filepath.Join(root, "AGENTS.md"), "## 旧的\n- 根目录这份。\n")
	nested := filepath.Join(root, ".agents", "AGENTS.md")
	write(t, nested, "## 新的\n- .agents 这份。\n")
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(nested, later, later); err != nil {
		t.Fatal(err)
	}

	s := newService(t, "")
	snap := s.OpenPath(root)

	if snap.Path != nested {
		t.Fatalf("document = %q, want the newer one", snap.Path)
	}
	if !strings.Contains(snap.Message, "两份") {
		t.Fatalf("duplicate not reported: %q", snap.Message)
	}
	if !strings.Contains(snap.Message, "AGENTS.md") {
		t.Fatalf("the leftover was not named: %q", snap.Message)
	}
}

// A launch starts on the document the author was last editing, so reopening the
// app does not silently drop a project back to the global file.
func TestLaunchRestoresTheLastScope(t *testing.T) {
	s, root := newProjectService(t)
	target, err := project.Find(root)
	if err != nil {
		t.Fatal(err)
	}

	again, err := New(s.global.store.Path, s.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if again.active.scope.Kind != "project" || again.active.info.ID != target.ID {
		t.Fatalf("launched on %+v, want the project", again.active.info)
	}

	again.UseGlobal()
	third, err := New(s.global.store.Path, s.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if third.active.scope.Kind != "global" {
		t.Fatalf("launched on %+v, want the global document", third.active.info)
	}
}

// Adopting a repository's existing AGENTS.md must not present the author's own
// words as the finished result: a section that was never compiled still needs
// the model, even though the document on disk already holds its text.
func TestAdoptedDocumentIsStillCompiled(t *testing.T) {
	root := newProject(t)
	source := "## 测试\n- 用 `bun test`。\n"
	write(t, filepath.Join(root, "AGENTS.md"), source)

	s := newService(t, "")
	var calls int64
	s.engine = blockedEngine(t, &calls)
	s.mu.Lock()
	s.model = "test"
	s.mu.Unlock()
	snap := s.OpenPath(root)

	if snap.Compiled {
		t.Fatalf("adopted text reported as compiled: %q", snap.Effective)
	}
	if len(snap.Conflicts) != 0 {
		t.Fatalf("an uncompiled section reported as a conflict: %+v", snap.Conflicts)
	}

	s.Compile(t.Context())
	if got := atomic.LoadInt64(&calls); got == 0 {
		t.Fatal("the model was never asked to translate the adopted text")
	}
	snap = s.Snapshot()
	if prompt.Stale(snap.Modules[0]) {
		t.Fatalf("section still stale after compiling: %+v", snap.Modules[0])
	}
}

// A section the team published is adopted as is, so a clone publishes the
// reviewed text without spending a model call.
func TestPublishedSectionIsAdoptedWithoutCallingTheModel(t *testing.T) {
	root := newProject(t)
	dir := filepath.Join(root, ".agents", "configs", "agentsmd")
	source := "## 测试\n- 用 `bun test`。\n"
	published := "## Testing\n- Run `bun test`.\n"
	write(t, filepath.Join(root, "AGENTS.md"), published)
	write(t, filepath.Join(dir, "source.md"), source)

	module := prompt.Parse(source)[0]
	manifest := store.Manifest{
		Version: 1,
		Options: prompt.DefaultOptions(),
		Sections: []store.Section{{
			ID:            module.ID,
			Title:         "Testing",
			SourceHash:    module.SourceHash,
			PublishedHash: prompt.Hash("- Run `bun test`."),
			Enabled:       true,
		}},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "state.json"), string(data))

	s := newService(t, "")
	var calls int64
	s.engine = blockedEngine(t, &calls)
	s.mu.Lock()
	s.model = "test"
	s.mu.Unlock()
	snap := s.OpenPath(root)

	if !strings.Contains(snap.Effective, "Run `bun test`") {
		t.Fatalf("published text not adopted: %q", snap.Effective)
	}
	if !snap.Compiled {
		t.Fatal("a published section reported as uncompiled")
	}
	s.Compile(t.Context())
	if got := atomic.LoadInt64(&calls); got != 0 {
		t.Fatalf("a clone spent %d model calls", got)
	}
}

// One translated section beside untouched ones is the mixed document this app
// exists to prevent, so it is not reported as finished and the page compiles
// the rest on launch.
func TestOneTranslatedSectionIsNotFinished(t *testing.T) {
	s, _ := newProjectService(t)
	s.SetRaw("## 一\n- 第一条。\n\n## 二\n- 第二条。\n")

	s.mu.Lock()
	s.active.modules[0] = prompt.Organize(s.active.modules[0], "## One\n- First.\n")
	s.active.applyCompiled()
	compiled := s.active.compiledOK
	s.mu.Unlock()

	if compiled {
		t.Fatal("a document with one translated section reported as finished")
	}

	snap := s.Snapshot()
	if len(snap.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v", snap.Conflicts)
	}
	if !prompt.Stale(snap.Modules[1]) {
		t.Fatal("the untouched section is not outstanding")
	}
}

// A gateway that answers with nothing once is retried rather than reported as a
// failure: one empty answer in a batch of sections must not leave the document
// half translated.
func TestEmptyAnswerIsRetried(t *testing.T) {
	s, _ := newProjectService(t)
	s.SetRaw("## 测试\n- 用 `bun test`。\n")

	var calls int64
	s.mu.Lock()
	s.model = "test"
	s.mu.Unlock()
	s.engine = flakyEngine(t, &calls, 1)

	snap := s.Compile(t.Context())
	if snap.CompileNote != "" {
		t.Fatalf("a retried section still failed: %q", snap.CompileNote)
	}
	if prompt.Stale(snap.Modules[0]) {
		t.Fatal("the section was left untranslated")
	}
	if got := atomic.LoadInt64(&calls); got < 2 {
		t.Fatalf("calls = %d, want a retry", got)
	}
}

// A hand-written document with no source and no record is the older layout. It
// is adopted as a source, and the page is told to ask where it should live,
// because adopting it changes the file's role from authored to generated.
func TestHandWrittenDocumentAsksWhereItLives(t *testing.T) {
	root := newProject(t)
	write(t, filepath.Join(root, "AGENTS.md"), "## 规则\n- 手写的。\n")

	s := newService(t, "")
	snap := s.OpenPath(root)
	if !snap.Migrating {
		t.Fatal("a hand-written document did not ask where it lives")
	}
	if snap.Raw != "## 规则\n- 手写的。\n" {
		t.Fatalf("text not adopted: %q", snap.Raw)
	}

	// Once the author settled it, the question is not asked again.
	snap = s.Migrate(store.DocumentRoot)
	if snap.Migrating {
		t.Fatal("the question came back after settling it")
	}
	again := newService(t, "")
	if again.OpenPath(root).Migrating {
		t.Fatal("a settled repository asked again on the next launch")
	}
}

// A repository the app adopted before the question existed already has a
// source and a record, so nothing on disk looks like a first open. It still
// never decided where its document lives, and it is still owed the question.
func TestAdoptedRepositoryIsStillAsked(t *testing.T) {
	root := newProject(t)
	configs := filepath.Join(root, filepath.FromSlash(store.ProjectConfigDir))
	write(t, filepath.Join(root, "AGENTS.md"), "## 规则\n- 手写的。\n")
	write(t, filepath.Join(configs, "source.md"), "## 规则\n- 手写的。\n")
	write(t, filepath.Join(configs, "state.json"), `{"version":1,"options":{},"sections":[]}`)

	s := newService(t, "")
	if !s.OpenPath(root).Migrating {
		t.Fatal("an adopted repository was never asked where its document lives")
	}
	if s.Migrate(store.DocumentRoot).Migrating {
		t.Fatal("the question survived being answered")
	}
}

// Choosing the nested place moves the document, removes the root file, and
// keeps the author's own words in an archive on this machine first: the
// repository in front of us may not be under version control at all.
func TestMigrateNestedMovesAndArchives(t *testing.T) {
	root := newProject(t)
	hand := "## 规则\n- 手写的。\n"
	write(t, filepath.Join(root, "AGENTS.md"), hand)

	s := newService(t, "")
	s.OpenPath(root)
	snap := s.Migrate(store.DocumentNested)

	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); err == nil {
		t.Fatal("the root document survived the move")
	}
	moved := filepath.Join(root, ".agents", "AGENTS.md")
	if _, err := os.Stat(moved); err != nil {
		t.Fatalf("document not moved: %v", err)
	}
	if snap.Path != moved {
		t.Fatalf("scope path = %q, want %q", snap.Path, moved)
	}
	// The move wrote the document itself; that write is not someone else's.
	if snap.Foreign {
		t.Fatal("the app reported its own move as an outside edit")
	}

	// The compiled file is the one the move replaces, so it is what the archive
	// holds: on a first adoption that is still the author's own text.
	s.mu.Lock()
	backupDir := filepath.Join(s.active.store.StateDir, "backups")
	s.mu.Unlock()
	entries, err := os.ReadDir(backupDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("nothing archived: %v", err)
	}
	found := false
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(backupDir, e.Name()))
		if err == nil && string(data) == hand {
			found = true
		}
	}
	if !found {
		t.Fatal("the replaced document is not in the archive")
	}

	// The choice travels with the repository, so every clone edits this file.
	m, ok, err := readManifest(t, root)
	if err != nil || !ok {
		t.Fatalf("manifest: ok=%v err=%v", ok, err)
	}
	if m.Document != store.DocumentNested {
		t.Fatalf("recorded location = %q", m.Document)
	}
}

// Choosing the root keeps the file where the format puts it and still records
// the decision, so the app never asks again.
func TestMigrateRootKeepsTheFileWhereToolsLook(t *testing.T) {
	root := newProject(t)
	write(t, filepath.Join(root, "AGENTS.md"), "## 规则\n- 留下的。\n")

	s := newService(t, "")
	s.OpenPath(root)
	s.Migrate(store.DocumentRoot)

	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatalf("root document removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "AGENTS.md")); err == nil {
		t.Fatal("a nested document appeared")
	}
	m, ok, err := readManifest(t, root)
	if err != nil || !ok {
		t.Fatalf("manifest: ok=%v err=%v", ok, err)
	}
	if m.Document != store.DocumentRoot {
		t.Fatalf("recorded location = %q", m.Document)
	}
}

func docPath(t *testing.T, root string) string {
	t.Helper()
	path, _ := store.ProjectDoc(root, "")
	return path
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
