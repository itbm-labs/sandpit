//go:build !linux

package vmm

import "errors"

var errLinux = errors.New("this command needs Linux")

func runGVisor([]string) int        { return fail(errLinux) }
func runKrun([]string) int          { return fail(errLinux) }
func runUnpack([]string) int        { return fail(errLinux) }
func runUnpackStack([]string) int   { return fail(errLinux) }
func runRemove([]string) int        { return fail(errLinux) }
func runDiskUsage([]string) int     { return fail(errLinux) }
func runDiskCopy([]string) int      { return fail(errLinux) }
func runDiskPlace([]string) int     { return fail(errLinux) }
func runGiveBack([]string) int      { return fail(errLinux) }
func runExport([]string) int        { return fail(errLinux) }
func runReviewList([]string) int    { return fail(errLinux) }
func runReviewGet([]string) int     { return fail(errLinux) }
func runReviewRefresh([]string) int { return fail(errLinux) }
func runShadowKeep([]string) int    { return fail(errLinux) }
func runProbe([]string) int         { return fail(errLinux) }
func runConnect([]string) int       { return fail(errLinux) }
