/*
 * fakekrun.c is a fake libkrun for the tests of package krun. The test
 * builds it with "go env CC" into a shared library with the soname
 * libkrun.so.1.
 *
 * Each call appends one line to the file that $SANDPIT_FAKEKRUN_LOG names.
 * The fake keeps the rules of libkrun 1.19.8 that the binding depends on:
 * the vsock calls must come in the right order, a listening vsock socket
 * must not exist, and an overlay file needs its virtio-fs device.
 *
 * $SANDPIT_FAKEKRUN_FAIL names a function that returns -EIO.
 * $SANDPIT_FAKEKRUN_START is the result of krun_start_enter (default
 * -EINVAL).
 *
 * Compile with -DFAKE_OMIT_DISK3 to leave out krun_add_disk3.
 */
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <unistd.h>

#include "libkrun.h"

#define MAX_CTX 64

enum { VSOCK_IMPLICIT, VSOCK_DISABLED, VSOCK_EXPLICIT };

static struct {
	int used;
	int vsock;
	int init_disabled;
	int root;
} ctxs[MAX_CTX];

static int fw_at_load = -1;

static void rec(const char *fmt, ...)
{
	const char *path = getenv("SANDPIT_FAKEKRUN_LOG");
	if (path == NULL || path[0] == '\0') {
		return;
	}
	FILE *f = fopen(path, "a");
	if (f == NULL) {
		return;
	}
	va_list ap;
	va_start(ap, fmt);
	vfprintf(f, fmt, ap);
	va_end(ap);
	fputc('\n', f);
	fclose(f);
}

static int32_t fail(const char *fn)
{
	const char *f = getenv("SANDPIT_FAKEKRUN_FAIL");
	return f != NULL && strcmp(f, fn) == 0 ? -EIO : 0;
}

static int bad_ctx(uint32_t ctx)
{
	return ctx >= MAX_CTX || !ctxs[ctx].used;
}

static int fw_loaded(void)
{
	void *h = dlopen("libkrunfw.so.5", RTLD_NOW | RTLD_NOLOAD);
	if (h == NULL) {
		return 0;
	}
	dlclose(h);
	return 1;
}

__attribute__((constructor)) static void fake_load(void)
{
	fw_at_load = fw_loaded();
}

static const char *s(const char *p)
{
	return p == NULL ? "(null)" : p;
}

int32_t krun_init_log(int target_fd, uint32_t level, uint32_t style, uint32_t options)
{
	rec("krun_init_log level=%u style=%u options=%u", level, style, options);
	if (target_fd >= 0) {
		/* Show the test which descriptor the fake got. */
		dprintf(target_fd, "fake libkrun log\n");
	}
	return fail("krun_init_log");
}

int32_t krun_create_ctx()
{
	int32_t rc = fail("krun_create_ctx");
	if (rc < 0) {
		return rc;
	}
	/*
	 * Use a free slot again, so that a test run with -count=N does not
	 * run out of slots. A binding that does not free its contexts still
	 * runs out.
	 */
	int id = -1;
	for (int i = 0; i < MAX_CTX; i++) {
		if (!ctxs[i].used) {
			id = i;
			break;
		}
	}
	if (id < 0) {
		return -ENOMEM;
	}
	memset(&ctxs[id], 0, sizeof ctxs[id]);
	ctxs[id].used = 1;
	rec("krun_create_ctx fw_at_load=%d fw=%d", fw_at_load, fw_loaded());
	return id;
}

int32_t krun_free_ctx(uint32_t ctx)
{
	rec("krun_free_ctx");
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	ctxs[ctx].used = 0;
	return 0;
}

int32_t krun_set_vm_config(uint32_t ctx, uint8_t num_vcpus, uint32_t ram_mib)
{
	rec("krun_set_vm_config cpus=%u mib=%u", num_vcpus, ram_mib);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	return fail("krun_set_vm_config");
}

int32_t krun_disable_implicit_vsock(uint32_t ctx)
{
	rec("krun_disable_implicit_vsock");
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	ctxs[ctx].vsock = VSOCK_DISABLED;
	return fail("krun_disable_implicit_vsock");
}

int32_t krun_add_vsock(uint32_t ctx, uint32_t tsi_features)
{
	rec("krun_add_vsock tsi=%u", tsi_features);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	if (ctxs[ctx].vsock != VSOCK_DISABLED) {
		return -EEXIST;
	}
	ctxs[ctx].vsock = VSOCK_EXPLICIT;
	return fail("krun_add_vsock");
}

int32_t krun_add_vsock_port2(uint32_t ctx, uint32_t port, const char *c_filepath, bool listen)
{
	struct stat st;

	rec("krun_add_vsock_port2 port=%u path=%s listen=%d", port, s(c_filepath), listen);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	if (listen && lstat(c_filepath, &st) == 0) {
		return -EEXIST;
	}
	if (ctxs[ctx].vsock == VSOCK_DISABLED) {
		return -ENODEV;
	}
	return fail("krun_add_vsock_port2");
}

int32_t krun_disable_implicit_init(uint32_t ctx)
{
	rec("krun_disable_implicit_init");
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	ctxs[ctx].init_disabled = 1;
	return fail("krun_disable_implicit_init");
}

int32_t krun_add_virtiofs3(uint32_t ctx, const char *c_tag, const char *c_path,
			   uint64_t shm_size, bool read_only)
{
	rec("krun_add_virtiofs3 tag=%s path=%s shm=%llu ro=%d implicit_init=%d", s(c_tag),
	    s(c_path), (unsigned long long)shm_size, read_only,
	    !bad_ctx(ctx) && !ctxs[ctx].init_disabled);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	if (strcmp(c_tag, KRUN_FS_ROOT_TAG) == 0) {
		ctxs[ctx].root = 1;
	}
	return fail("krun_add_virtiofs3");
}

int32_t krun_fs_add_overlay_file(uint32_t ctx, const char *fs_tag, const char *path,
				 const uint8_t *data, size_t data_len, uint32_t mode,
				 bool one_shot)
{
	/* FNV-1a over the data: the test compares it with the init file. */
	uint64_t h = 14695981039346656037ULL;
	for (size_t i = 0; i < data_len; i++) {
		h = (h ^ data[i]) * 1099511628211ULL;
	}
	rec("krun_fs_add_overlay_file tag=%s path=%s len=%zu fnv=%016llx mode=%o one_shot=%d",
	    s(fs_tag), s(path), data_len, (unsigned long long)h, mode, one_shot);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	if (strcmp(fs_tag, KRUN_FS_ROOT_TAG) != 0 || !ctxs[ctx].root) {
		return -ENOENT;
	}
	return fail("krun_fs_add_overlay_file");
}

#ifndef FAKE_OMIT_DISK3
int32_t krun_add_disk3(uint32_t ctx, const char *block_id, const char *disk_path,
		       uint32_t disk_format, bool read_only, bool direct_io, uint32_t sync_mode)
{
	rec("krun_add_disk3 id=%s path=%s format=%u ro=%d direct=%d sync=%u", s(block_id),
	    s(disk_path), disk_format, read_only, direct_io, sync_mode);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	return fail("krun_add_disk3");
}
#endif

int32_t krun_add_virtiofs4(uint32_t ctx, const char *c_tag, const char *c_path,
			   uint64_t shm_size, bool read_only, uint32_t semantics)
{
	rec("krun_add_virtiofs4 tag=%s path=%s shm=%llu ro=%d semantics=%u", s(c_tag), s(c_path),
	    (unsigned long long)shm_size, read_only, semantics);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	return fail("krun_add_virtiofs4");
}

int32_t krun_add_net_unixgram(uint32_t ctx, const char *c_path, int fd, uint8_t *const c_mac,
			      uint32_t features, uint32_t flags)
{
	rec("krun_add_net_unixgram path=%s fd_given=%d mac=%02x:%02x:%02x:%02x:%02x:%02x "
	    "features=%u flags=%u",
	    s(c_path), fd >= 0, c_mac[0], c_mac[1], c_mac[2], c_mac[3], c_mac[4], c_mac[5],
	    features, flags);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	if ((fd >= 0) == (c_path != NULL)) {
		return -EINVAL;
	}
	if (fd >= 0) {
		/* Show the test which socket the fake got. */
		send(fd, "fake frame", 10, 0);
	}
	return fail("krun_add_net_unixgram");
}

int32_t krun_disable_implicit_console(uint32_t ctx)
{
	rec("krun_disable_implicit_console");
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	return fail("krun_disable_implicit_console");
}

int32_t krun_add_serial_console_default(uint32_t ctx, int input_fd, int output_fd)
{
	rec("krun_add_serial_console_default in=%d out_given=%d", input_fd, output_fd >= 0);
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	if (output_fd >= 0) {
		dprintf(output_fd, "fake console\n");
	}
	return fail("krun_add_serial_console_default");
}

int32_t krun_set_kernel_console(uint32_t ctx, const char *console_id)
{
	rec("krun_set_kernel_console id=%s", s(console_id));
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	return fail("krun_set_kernel_console");
}

int32_t krun_start_enter(uint32_t ctx)
{
	rec("krun_start_enter");
	if (bad_ctx(ctx)) {
		return -ENOENT;
	}
	ctxs[ctx].used = 0;
	const char *rc = getenv("SANDPIT_FAKEKRUN_START");
	return rc != NULL ? atoi(rc) : -EINVAL;
}
