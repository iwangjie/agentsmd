package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"

	"agentsmd/internal/desk"
)

func main() {
	// One copy of the app owns AGENTS.md. A second launch hands its command
	// line to the running one and exits, so two windows can never compile over
	// each other's work.
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	stateDir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		stateDir = filepath.Join(os.Getenv("HOME"), "Library", "Application Support", "AgentsMD")
	}

	service, err := desk.New("", stateDir)
	if err != nil {
		log.Fatal(err)
	}
	mygo.BindAs("Agents", service)

	// A folder on the command line opens as a project: `agentsmd ~/code/app`.
	// The launch's own arguments are read here because the app registers no
	// document types, so MyGo has nothing to hand over on its own.
	launchDir := dirArg(os.Args[1:])

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "AgentsMD",
			Width:           1180,
			Height:          760,
			MinWidth:        900,
			MinHeight:       560,
			BackgroundColor: "light-dark(#f5f5f7, #111113)",
			StateKey:        "main",
			URL:             "/",
			TitleBarStyle:   mygo.TitleBarHidden,
			TrafficLightPosition: &mygo.Point{
				X: 18,
				Y: 22,
			},
		})
		desk.Attach(service, win)
		mygo.App.SetMenu(appMenu(service))
		if launchDir != "" {
			service.OpenPath(launchDir)
			desk.Announce(win)
		}
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// dirArg is the first command-line argument that names an existing folder.
// Flags are skipped, so a launch from a terminal either picks the project the
// author meant or starts on the global document.
func dirArg(args []string) string {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		info, err := os.Stat(arg)
		if err != nil || !info.IsDir() {
			continue
		}
		abs, err := filepath.Abs(arg)
		if err != nil {
			return arg
		}
		return abs
	}
	return ""
}

// openProject asks for a folder and shows it, reporting what went wrong on the
// page rather than in a dialog the author never expected.
func openProject(service *desk.Service) {
	service.OpenProject()
	if win := mygo.FocusedWindow(); win != nil {
		desk.Announce(win)
	}
}

// appMenu is the native menu bar: the file and edit menus the app needs, plus
// a window menu. Roles carry their own labels and shortcuts.
func appMenu(service *desk.Service) *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Label: "文件", Submenu: []*mygo.MenuItem{
			{Label: "打开项目…", Accelerator: "CmdOrCtrl+O", Click: func(*mygo.MenuItem, *mygo.Window) {
				go openProject(service)
			}},
			mygo.Separator(),
			{Label: "在访达中显示 AGENTS.md", Accelerator: "CmdOrCtrl+Shift+O", Click: func(*mygo.MenuItem, *mygo.Window) {
				_ = service.Reveal()
			}},
			{Label: "打开备份文件夹", Click: func(*mygo.MenuItem, *mygo.Window) {
				_ = service.RevealBackups()
			}},
			mygo.Separator(),
			{Role: mygo.RoleClose},
		}},
		{Role: mygo.RoleEditMenu},
		{Role: mygo.RoleWindowMenu},
	})
}
