package tshell

import (
	"math"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	minZoomLevel = 0.6
	maxZoomLevel = 2.0
	zoomStep     = 0.1
)

func ClampZoom(value float64) float64 {
	if value < minZoomLevel {
		return minZoomLevel
	}
	if value > maxZoomLevel {
		return maxZoomLevel
	}
	return math.Round(value*100) / 100
}

func stepZoom(win *application.WebviewWindow, delta float64) {
	if win == nil {
		return
	}
	next := ClampZoom(win.GetZoom() + delta)
	win.SetZoom(next)
}

func (r *Runtime) activeWebviewWindow() *application.WebviewWindow {
	if r.app != nil {
		if cur := r.app.Window.Current(); cur != nil {
			if wv, ok := cur.(*application.WebviewWindow); ok {
				return wv
			}
		}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.lastFocusedWin != nil {
		return r.lastFocusedWin
	}
	for _, inst := range r.instances {
		if inst.win != nil && !inst.closed.Load() {
			return inst.win
		}
	}
	return r.launcherWin
}

func (r *Runtime) buildMenu() (*application.Menu, *application.Menu) {
	menu := r.app.NewMenu()

	appTitle := r.cfg.Name
	if appTitle == "" {
		appTitle = "TShell"
	}

	appMenu := menu.AddSubmenu(appTitle)
	appMenu.AddRole(application.About)
	appMenu.AddSeparator()
	appMenu.Add("Mini-App Launcher…").SetAccelerator("CmdOrCtrl+Shift+l").OnClick(func(_ *application.Context) {
		go r.OpenLauncher()
	})
	appMenu.Add("Current App Settings…").OnClick(func(_ *application.Context) {
		go r.openActiveAppSettings()
	})
	appMenu.AddSeparator()
	appMenu.AddRole(application.Hide)
	appMenu.AddRole(application.HideOthers)
	appMenu.AddRole(application.ShowAll)
	appMenu.AddSeparator()
	appMenu.AddRole(application.Quit)

	appsMenu := menu.AddSubmenu("Apps")
	r.populateAppsSubmenu(appsMenu)

	fileMenu := menu.AddSubmenu("File")
	fileMenu.AddRole(application.CloseWindow)

	editMenu := menu.AddSubmenu("Edit")
	editMenu.AddRole(application.Undo)
	editMenu.AddRole(application.Redo)
	editMenu.AddSeparator()
	editMenu.AddRole(application.Cut)
	editMenu.AddRole(application.Copy)
	editMenu.AddRole(application.Paste)
	editMenu.AddRole(application.SelectAll)

	viewMenu := menu.AddSubmenu("View")
	viewMenu.Add("Reload Page").SetAccelerator("CmdOrCtrl+r").OnClick(func(_ *application.Context) {
		if win := r.activeWebviewWindow(); win != nil {
			win.Reload()
		}
	})
	viewMenu.Add("Force Reload").SetAccelerator("CmdOrCtrl+Shift+r").OnClick(func(_ *application.Context) {
		if win := r.activeWebviewWindow(); win != nil {
			win.ForceReload()
		}
	})
	viewMenu.AddSeparator()
	viewMenu.Add("Zoom In").SetAccelerator("CmdOrCtrl+plus").OnClick(func(_ *application.Context) {
		stepZoom(r.activeWebviewWindow(), zoomStep)
	})
	viewMenu.Add("Zoom Out").SetAccelerator("CmdOrCtrl+-").OnClick(func(_ *application.Context) {
		stepZoom(r.activeWebviewWindow(), -zoomStep)
	})
	viewMenu.Add("Actual Size").SetAccelerator("CmdOrCtrl+0").OnClick(func(_ *application.Context) {
		if win := r.activeWebviewWindow(); win != nil {
			win.SetZoom(1.0)
		}
	})
	viewMenu.AddSeparator()
	viewMenu.AddRole(application.ToggleFullscreen)

	windowMenu := menu.AddSubmenu("Window")
	windowMenu.AddRole(application.Minimise)
	windowMenu.AddRole(application.Zoom)
	windowMenu.AddSeparator()
	windowMenu.AddRole(application.BringAllToFront)

	return menu, appsMenu
}

func (r *Runtime) populateAppsSubmenu(appsMenu *application.Menu) {
	if appsMenu == nil {
		return
	}
	appsMenu.Add("Open Launcher…").SetAccelerator("CmdOrCtrl+Shift+l").OnClick(func(_ *application.Context) {
		go r.OpenLauncher()
	})
	apps := r.registry.List()
	if len(apps) > 0 {
		appsMenu.AddSeparator()
	}
	for _, m := range apps {
		appID := m.ID
		appsMenu.Add(m.Name).OnClick(func(_ *application.Context) {
			go func() {
				_ = r.LaunchApp(appID)
			}()
		})
	}
}

func (r *Runtime) rebuildAppsMenu() {
	r.mu.RLock()
	rootMenu := r.rootMenu
	appsMenu := r.appsMenu
	r.mu.RUnlock()
	if rootMenu == nil || appsMenu == nil {
		return
	}
	appsMenu.Clear()
	r.populateAppsSubmenu(appsMenu)
	rootMenu.Update()
}
