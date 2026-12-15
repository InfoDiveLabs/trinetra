package pluginhost

import (
	"fmt"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestUnconsentedPlacementNeverReachesRows(t *testing.T) {
	r := newColRig(t)
	p := colPlugin("p", manifest.SlotContainerColumn, "c", manifest.PermDockerRead)
	p.GrantedPlacements = nil
	r.inv.add(p)
	st := colPlugin("q", manifest.SlotDashboardStat, "s")
	st.GrantedPlacements = nil
	r.inv.add(st)
	r.f.setRows(echoCells("v-"))
	res := r.hooks("container", manifest.RoleViewer, "web")
	r.ui.rows.wait()
	tiles, err := r.ui.StatTiles(manifest.RoleViewer)
	r.ui.rows.wait()
	if len(res.Columns) != 0 || len(tiles) != 0 || err != nil {
		t.Fatalf("columns %+v tiles %+v %v", res.Columns, tiles, err)
	}
	if r.f.nRows() != 0 || r.f.nSlots() != 0 {
		t.Fatalf("the plugin was called without consent: %d rows, %d slots", r.f.nRows(), r.f.nSlots())
	}
}

func TestColumnCapAndOnePluginsFailureIsItsOwn(t *testing.T) {
	r := newColRig(t)
	for i := 0; i < 6; i++ {
		r.inv.add(colPlugin(fmt.Sprintf("p%d", i), manifest.SlotContainerColumn, fmt.Sprintf("c%d", i), manifest.PermDockerRead))
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	r.f.setRows(func(req protocol.RowsRequest) (protocol.RowsResult, error) {
		switch req.SlotID {
		case "c0":
			<-release
		case "c1":
			panic("plugin crashed")
		}
		return echoCells("v-")(req)
	})
	start := time.Now()
	res := r.hooks("container", manifest.RoleViewer, "web")
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("took %v", d)
	}
	if len(res.Columns) != maxPluginColumns {
		t.Fatalf("%d columns, want the cap %d", len(res.Columns), maxPluginColumns)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		res = r.hooks("container", manifest.RoleViewer, "web")
		if cellsOf(res, 2)["web"].Text == "v-web" && cellsOf(res, 3)["web"].Text == "v-web" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the healthy columns never filled: %+v", res.Columns)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(cellsOf(res, 0)) != 0 || len(cellsOf(res, 1)) != 0 {
		t.Errorf("a hung or crashed plugin showed cells: %+v", res.Columns[:2])
	}
}
