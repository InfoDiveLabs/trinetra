package web

import (
	"net/http"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// pluginChannelKind is one channel kind offered by an enabled plugin that holds alerts.deliver.
type pluginChannelKind struct {
	Type   string
	Label  string
	Plugin string
	Kind   string
	Fields []manifest.ChannelField
}

type pluginFieldView struct {
	Name, ClearName, Title, Description, Value string
	Secret, Set                                bool
}

type pluginKindView struct {
	Type, Label string
	Fields      []pluginFieldView
}

func pluginChannelKinds(d Deps) []pluginChannelKind {
	mgr := pluginManager(d)
	if mgr == nil {
		return nil
	}
	list, err := mgr.List()
	if err != nil {
		return nil
	}
	var out []pluginChannelKind
	for _, st := range list {
		if st.State != plugin.StateEnabled || len(manifest.Missing(st.Granted, []manifest.Permission{manifest.PermAlertsDeliver})) > 0 {
			continue
		}
		name := st.Manifest.Name
		if name == "" {
			name = st.ID
		}
		for _, ch := range st.Manifest.Contributes.Channels {
			out = append(out, pluginChannelKind{
				Type: "plugin:" + st.ID + "/" + ch.Kind, Label: ch.Title + " (" + name + ")",
				Plugin: st.ID, Kind: ch.Kind, Fields: ch.Fields,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out
}

func findPluginChannelKind(kinds []pluginChannelKind, typ string) (pluginChannelKind, bool) {
	for _, k := range kinds {
		if k.Type == typ {
			return k, true
		}
	}
	return pluginChannelKind{}, false
}

func pluginFieldName(k pluginChannelKind, key string) string {
	return "pset." + k.Plugin + "." + k.Kind + "." + key
}

// pluginKindViews renders every kind's form fields; cc's stored values fill only its own kind, secrets never.
func pluginKindViews(kinds []pluginChannelKind, cc *config.ChannelConfig) []pluginKindView {
	out := make([]pluginKindView, 0, len(kinds))
	for _, k := range kinds {
		v := pluginKindView{Type: k.Type, Label: k.Label}
		for _, f := range k.Fields {
			fv := pluginFieldView{Name: pluginFieldName(k, f.Key), Title: f.Title, Description: f.Description, Secret: f.Secret}
			fv.ClearName = fv.Name + ".clear"
			if cc != nil && cc.Type == k.Type {
				fv.Set = cc.Settings[f.Key] != ""
				if !f.Secret {
					fv.Value = cc.Settings[f.Key]
				}
			}
			if !f.Required {
				fv.Title += " (optional)"
			}
			v.Fields = append(v.Fields, fv)
		}
		out = append(out, v)
	}
	return out
}

func isOrphanPluginType(kinds []pluginChannelKind, typ string) bool {
	if !strings.HasPrefix(typ, "plugin:") {
		return false
	}
	_, ok := findPluginChannelKind(kinds, typ)
	return !ok
}

// applyPluginChannelSettings stores the declared fields of the channel's plugin kind; other keys are ignored.
func applyPluginChannelSettings(newCfg *config.Config, name string, r *http.Request, kinds []pluginChannelKind) error {
	cc, _ := newCfg.GetChannel(name)
	k, ok := findPluginChannelKind(kinds, cc.Type)
	if !ok {
		return nil
	}
	for _, f := range k.Fields {
		field := pluginFieldName(k, f.Key)
		v := strings.TrimSpace(r.FormValue(field))
		switch {
		case v != "":
		case f.Secret && r.FormValue(field+".clear") == "":
			continue
		}
		if err := newCfg.SetChannelField(name, "setting."+f.Key, v); err != nil {
			return err
		}
	}
	return nil
}
