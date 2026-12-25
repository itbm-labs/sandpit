package sandbox

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The free space of the host. The disks of the sandboxes, the templates and
// the state of the daemon are on the same file system (the data folder), so
// a sandbox without a disk limit can fill it, and all the sandboxes and the
// daemon then fail. The manager sends one host-disk alert when the free
// space goes below diskspace.LowBytes: while a sandbox runs (hostDiskLoop),
// and before a create or a start. It sends the next one only after the free
// space was good again.

const (
	// defaultHostDiskInterval is the time between two checks of the free
	// space. A check is one call of the kernel.
	defaultHostDiskInterval = time.Minute
	// hostDiskGood is the free space at which the alert is ready again. It
	// is more than diskspace.LowBytes, so that a free space that goes up
	// and down near the level does not send an alert each time.
	hostDiskGood = diskspace.LowBytes + diskspace.LowBytes/10
	// maxLargest is the number of sandboxes that the alert names.
	maxLargest = 3
)

// hostDiskLoop checks the free space of the host while a sandbox runs.
func (m *manager) hostDiskLoop() {
	tick := time.NewTicker(m.hostDiskEvery)
	defer tick.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-tick.C:
		}
		if _, running := m.counts(); running > 0 {
			m.checkHostDisk()
		}
	}
}

// checkHostDisk sends the host-disk alert when the free space of the data
// folder is low and the user does not know it yet. It does not wait for the
// alert, because the alert needs the size of each sandbox. With no value
// for the free space, it does nothing.
func (m *manager) checkHostDisk() {
	free, err := m.diskFree(m.paths.DataDir)
	if err != nil {
		m.log.Debug("cannot read the free disk space of the host", "err", err)
		return
	}
	m.mu.Lock()
	was := m.hostDiskLow
	switch {
	case free < diskspace.LowBytes:
		m.hostDiskLow = true
	case free >= hostDiskGood:
		m.hostDiskLow = false
	}
	low := m.hostDiskLow
	m.mu.Unlock()
	switch {
	case low && !was:
		m.log.Warn("the disk of the host has little free space", "free", free)
		m.goBackground(func() { m.alertHostDisk(free) })
	case was && !low:
		m.log.Info("the disk of the host has free space again", "free", free)
	}
}

// alertHostDisk sends the host-disk alert for free bytes of free space. The
// alert names the largest sandboxes and the commands that free space.
func (m *manager) alertHostDisk(free int64) {
	_, list := m.diskUsage(m.ctx)
	if m.ctx.Err() != nil {
		return
	}
	list = slices.DeleteFunc(list, func(u Usage) bool { return u.Bytes <= 0 })
	slices.SortStableFunc(list, func(a, b Usage) int {
		switch {
		case a.Bytes > b.Bytes:
			return -1
		case a.Bytes < b.Bytes:
			return 1
		}
		return 0
	})
	list = list[:min(len(list), maxLargest)]
	msg := fmt.Sprintf("The disk of the host has only %s free. When it is full, the sandboxes and the daemon fail.", termtext.Size(free))
	details := map[string]string{
		"free":  strconv.FormatInt(free, 10),
		"limit": strconv.FormatInt(diskspace.LowBytes, 10),
	}
	if len(list) > 0 {
		var names, texts []string
		for _, u := range list {
			names = append(names, u.Name)
			texts = append(texts, u.Name+" ("+termtext.Size(u.Bytes)+")")
		}
		what := "The largest sandboxes are "
		if len(texts) == 1 {
			what = "The largest sandbox is "
		} else {
			texts = append(texts[:len(texts)-2], texts[len(texts)-2]+" and "+texts[len(texts)-1])
		}
		msg += " " + what + strings.Join(texts, ", ") + "."
		details["sandboxes"] = strings.Join(names, ",")
	}
	msg += " To see what Sandpit uses, run: sandpit df. To remove the templates that no sandbox uses, run: sandpit template prune --all. To remove a sandbox with its disk, run: sandpit rm NAME"
	m.alert("", events.AlertHostDisk, msg, details)
}
