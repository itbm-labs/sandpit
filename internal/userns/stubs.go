package userns

import "github.com/opencontainers/runtime-spec/specs-go"

// This file holds the stubs of the implementation. Replace each stub.

func newPlan() (Plan, error)                                    { panic("unimplemented") }
func (p Plan) outerUIDMap() []string                            { panic("unimplemented") }
func (p Plan) outerGIDMap() []string                            { panic("unimplemented") }
func (p Plan) innerMappings() (uid, gid []specs.LinuxIDMapping) { panic("unimplemented") }
func (p Plan) guestToHost(int, int) (int, int, bool)            { panic("unimplemented") }
func (p Plan) writeMappings(int) error                          { panic("unimplemented") }
