package pluginsdk_test

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

// TestHostCallTypesNameable keeps the request and response types of the ping and log file calls usable without importing an internal package.
func TestHostCallTypesNameable(t *testing.T) {
	var (
		ping func(*pluginsdk.Plugin, pluginsdk.PingRequest) (pluginsdk.PingResponse, error)               = (*pluginsdk.Plugin).Ping
		list func(*pluginsdk.Plugin) (pluginsdk.LogFilesResponse, error)                                  = (*pluginsdk.Plugin).LogFiles
		read func(*pluginsdk.Plugin, pluginsdk.ReadLogFileRequest) (pluginsdk.ReadLogFileResponse, error) = (*pluginsdk.Plugin).ReadLogFile
		_                                                                                                 = pluginsdk.LogFileInfo{}
		_                                                                                                 = pluginsdk.PingRequest{Host: "h", Count: 1, TimeoutMS: 100}
		_                                                                                                 = pluginsdk.ReadLogFileRequest{Path: "/var/log/x.log", Offset: -1, Max: 1}
	)
	if ping == nil || list == nil || read == nil {
		t.Fatal("nil method value")
	}
}
