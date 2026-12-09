//go:build !linux

package main

import "github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"

func collect(*pluginsdk.Plugin, string) map[string]bool { return nil }
