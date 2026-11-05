package desk

import (
	"strings"

	"github.com/egoist/mygo"

	"agentsmd/internal/prompt"
)

// pickFolder asks for a directory. The dialog stands as a sheet on the window
// when there is one, so the app keeps its place behind it.
func (s *Service) pickFolder() ([]string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:            mygo.FocusedWindow(),
		Title:             "选择项目",
		Message:           "选仓库里的任意位置，文档写在它的 .agents 目录",
		ButtonLabel:       "打开",
		Directory:         true,
		CreateDirectories: true,
	})
	return paths, err
}

func mygoShellOpen(path string) error { return mygo.Shell.OpenPath(path) }

func mygoShellReveal(path string) { mygo.Shell.ShowItemInFolder(path) }

// removeModule deletes one module's heading and body from a raw document,
// leaving the text that follows it intact.
func removeModule(raw string, m prompt.Module) string {
	lines := strings.Split(raw, "\n")
	if m.Title == "" {
		return raw
	}
	heading := strings.Repeat("#", m.Level) + " " + m.Title
	start, end := -1, len(lines)
	for i, line := range lines {
		if start < 0 {
			if strings.TrimSpace(line) == heading {
				start = i
			}
			continue
		}
		if lvl, _, ok := prompt.Heading(line); ok && lvl <= m.Level {
			end = i
			break
		}
	}
	if start < 0 {
		return raw
	}
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	out := append(append([]string{}, lines[:start]...), lines[end:]...)
	return strings.TrimLeft(strings.Join(out, "\n"), "\n")
}

// friendlyError turns a gateway error into what the author can act on.
func friendlyError(err error) string {
	text := err.Error()
	switch {
	case strings.Contains(text, "switched off"), strings.Contains(text, "is not served"):
		return "所选模型在 magpie 里已关闭或不再提供，在设置里换一个模型"
	case strings.Contains(text, "no access to model"):
		return "所选模型没有访问权限，在设置里换一个模型"
	case strings.Contains(text, "invalid converted request type"):
		return "所选模型不接受这种请求，在设置里换一个模型"
	case strings.Contains(text, "Connection refused"), strings.Contains(text, "connect: connection refused"):
		return "连不上模型服务，确认它在运行"
	case strings.Contains(text, "context deadline exceeded"), strings.Contains(text, "超时"):
		return "模型服务没有及时返回"
	}
	if len(text) > 200 {
		return text[:200] + "…"
	}
	return text
}
