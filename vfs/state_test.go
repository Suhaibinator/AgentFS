package vfs

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"testing"
)

func fixtureState() *State {
	s := NewState()
	s.Mounts["/code/repo"] = Mount{
		Provider: "memory", Repository: "example", Commit: "base", Branch: "main",
	}
	s.Env["PAGER"] = "cat"
	file := func(contents string) Node {
		return Node{Kind: File, Ref: s.storeBlob([]byte(contents)), Mode: 0644}
	}
	s.Pending["/code/repo"] = []LocalCommit{{
		ID: "local", Message: "create file", Changes: map[string]Node{"/code/repo/file": file("one")},
	}}
	s.Index["/code/repo/file"] = file("two")
	s.Overlay["/code/repo/file"] = file("three")
	s.Overlay["/note"] = file("three")
	return s
}

func TestStateCloneRoundTripAndPrune(t *testing.T) {
	s := fixtureState()
	// A Go shell caller can use source that JSON strings would normalize.
	definition := "emit() { echo '\xff'; }"
	s.Functions["emit"] = []byte(definition)
	orphan := s.storeBlob([]byte("obsolete"))
	copy := s.Clone()
	if err := copy.Validate(); err != nil {
		t.Fatal(err)
	}
	copy.Prune()
	if len(copy.Blobs) != 3 || copy.Blobs[orphan] != nil {
		t.Fatal("pruning failed to retain exactly the referenced file versions")
	}
	saved, err := json.Marshal(copy)
	if err != nil {
		t.Fatal(err)
	}
	var restored State
	if err := json.Unmarshal(saved, &restored); err != nil {
		t.Fatal(err)
	}
	if err := restored.Validate(); err != nil {
		t.Fatal(err)
	}
	restored.InitMaps()
	if got := string(restored.Blobs[restored.Index["/code/repo/file"].Ref]); got != "two" {
		t.Fatalf("staged contents = %q", got)
	}
	if got := string(restored.Functions["emit"]); got != definition {
		t.Fatalf("restored definition = %q, want %q", got, definition)
	}
	delete(copy.Pending["/code/repo"][0].Changes, "/code/repo/file")
	delete(copy.Env, "PAGER")
	copy.Functions["emit"][0] = 's'
	delete(copy.Functions, "emit")
	copy.Blobs[copy.Index["/code/repo/file"].Ref][0] = 'b'
	if err := s.Validate(); err != nil {
		t.Fatal("mutating cloned blob corrupted original", err)
	}
	if len(s.Pending["/code/repo"][0].Changes) != 1 || s.Env["PAGER"] != "cat" || len(s.Blobs) != 4 {
		t.Fatal("mutating cloned state affected original")
	}
	if got := string(s.Functions["emit"]); got != definition {
		t.Fatalf("mutating cloned function affected original: %q", got)
	}
}

func TestStateValidation(t *testing.T) {
	for name, mutate := range map[string]func(*State){
		"version": func(s *State) { s.Version++ },
		"cwd":     func(s *State) { s.Cwd = "/code/../" },
		"mount overlap": func(s *State) {
			s.Mounts["/code"] = s.Mounts["/code/repo"]
		},
		"empty provider": func(s *State) { s.Mounts["/code/repo"] = Mount{Repository: "a", Commit: "b"} },
		"missing blob":   func(s *State) { delete(s.Blobs, s.Index["/code/repo/file"].Ref) },
		"corrupt blob":   func(s *State) { s.Blobs[s.Index["/code/repo/file"].Ref][0]++ },
		"function name":  func(s *State) { s.Functions["2emit"] = []byte("2emit() { :; }") },
		"empty function": func(s *State) { s.Functions["emit"] = nil },
		"nul in function": func(s *State) {
			s.Functions["emit"] = []byte("emit() { echo '\x00'; }")
		},
		"unclean path":   func(s *State) { s.Overlay["/a/../b"] = Node{Kind: Dir} },
		"root edit":      func(s *State) { s.Overlay["/"] = Node{Kind: Dir} },
		"shadowed mount": func(s *State) { s.Overlay["/code"] = Node{Kind: Delete} },
		"unknown kind":   func(s *State) { s.Overlay["/note"] = Node{Kind: "unknown"} },
		"invalid mode":   func(s *State) { s.Overlay["/note"] = Node{Kind: Dir, Mode: fs.ModeDevice} },
		"index scope":    func(s *State) { s.Index["/notes"] = s.Overlay["/note"] },
		"commit scope": func(s *State) {
			s.Pending["/code/repo"][0].Changes["/code/repository/file"] = Node{Kind: Delete}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixtureState()
			mutate(s)
			if err := s.Validate(); err == nil {
				t.Fatal("accepted invalid state")
			}
		})
	}
}

func TestLegacyStateWritesCurrentSnapshot(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("version %d", version), func(t *testing.T) {
			legacy := fixtureState()
			legacy.Version = version
			legacy.Functions["emit"] = []byte("emit() { echo '\xff'; }")
			if err := legacy.Validate(); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(legacy)
			if err != nil {
				t.Fatal(err)
			}
			if legacy.Version != version {
				t.Fatalf("marshal mutated the caller's version: %d", legacy.Version)
			}
			var restored State
			if err := json.Unmarshal(data, &restored); err != nil {
				t.Fatal(err)
			}
			if restored.Version != StateVersion {
				t.Fatalf("snapshot version = %d, want %d", restored.Version, StateVersion)
			}
			restored.InitMaps()
			restored.Version = legacy.Version
			if !reflect.DeepEqual(&restored, legacy) {
				t.Fatalf("legacy state changed during migration: %+v", restored)
			}
		})
	}
}

func TestMinimalStateAndRootMount(t *testing.T) {
	var restored State
	if err := json.Unmarshal([]byte(`{"version":1,"cwd":"/"}`), &restored); err != nil {
		t.Fatal(err)
	}
	restored.InitMaps()
	if restored.Functions == nil || len(restored.Functions) != 0 {
		t.Fatalf("legacy snapshot function table = %v", restored.Functions)
	}
	restored.Mounts["/"] = Mount{Provider: "memory", Repository: "repo", Commit: "c"}
	restored.Index["/hello"] = Node{Kind: Delete}
	if err := restored.Validate(); err != nil {
		t.Fatal(err)
	}
}
