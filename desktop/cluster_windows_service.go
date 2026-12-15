package desktop

import (
	"github.com/wailsapp/wails/v3/pkg/application"
	"strconv"
)

type ClusterWindows struct{ app *application.App }

func NewClusterWindows(app *application.App) *ClusterWindows { return &ClusterWindows{app} }
func (s *ClusterWindows) Open(id int) {
	if id < 1 {
		return
	}
	s.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Kubernetes · infra-ops", URL: "/?cluster=" + strconv.Itoa(id), Width: 1360, Height: 880, MinWidth: 900, MinHeight: 600,
	}).Center()
}
