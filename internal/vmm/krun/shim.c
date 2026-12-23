//go:build linux && cgo

/*
 * shim.c loads libkrunfw and libkrun at run time and calls libkrun for
 * package krun. See shim.h.
 */

#include <dlfcn.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "libkrun.h"
#include "shim.h"

/*
 * The kernel console is the first serial port: an 8250 UART on x86-64, and
 * a PL011 UART on Arm64.
 */
#if defined(__aarch64__)
#define SK_SERIAL_CONSOLE "ttyAMA0"
#else
#define SK_SERIAL_CONSOLE "ttyS0"
#endif

/* The init file in the boot folder. The libkrun kernel command line has
 * init=/init.krun. */
#define SK_INIT_NAME "init.krun"
#define SK_INIT_MODE 0100755

/*
 * The function table. The types come from the vendored header, so the
 * compiler checks each call against the libkrun v1.19.8 declarations.
 */
struct sk_lib {
	void *fw;
	void *krun;
	__typeof__(krun_init_log) *init_log;
	__typeof__(krun_create_ctx) *create_ctx;
	__typeof__(krun_free_ctx) *free_ctx;
	__typeof__(krun_set_vm_config) *set_vm_config;
	__typeof__(krun_disable_implicit_vsock) *disable_implicit_vsock;
	__typeof__(krun_add_vsock) *add_vsock;
	__typeof__(krun_add_vsock_port2) *add_vsock_port2;
	__typeof__(krun_disable_implicit_init) *disable_implicit_init;
	__typeof__(krun_add_virtiofs3) *add_virtiofs3;
	__typeof__(krun_fs_add_overlay_file) *fs_add_overlay_file;
	__typeof__(krun_add_disk3) *add_disk3;
	__typeof__(krun_add_virtiofs4) *add_virtiofs4;
	__typeof__(krun_add_net_unixgram) *add_net_unixgram;
	__typeof__(krun_disable_implicit_console) *disable_implicit_console;
	__typeof__(krun_add_serial_console_default) *add_serial_console_default;
	__typeof__(krun_set_kernel_console) *set_kernel_console;
	__typeof__(krun_start_enter) *start_enter;
};

#define SK_SYM(field) { "krun_" #field, offsetof(struct sk_lib, field) }

static const struct {
	const char *name;
	size_t off;
} sk_syms[] = {
	SK_SYM(init_log),
	SK_SYM(create_ctx),
	SK_SYM(free_ctx),
	SK_SYM(set_vm_config),
	SK_SYM(disable_implicit_vsock),
	SK_SYM(add_vsock),
	SK_SYM(add_vsock_port2),
	SK_SYM(disable_implicit_init),
	SK_SYM(add_virtiofs3),
	SK_SYM(fs_add_overlay_file),
	SK_SYM(add_disk3),
	SK_SYM(add_virtiofs4),
	SK_SYM(add_net_unixgram),
	SK_SYM(disable_implicit_console),
	SK_SYM(add_serial_console_default),
	SK_SYM(set_kernel_console),
	SK_SYM(start_enter),
};

static void sk_dlerror(char *err, const char *what, const char *path)
{
	const char *e = dlerror();
	snprintf(err, SK_ERRLEN, "cannot load %s %s: %s", what, path, e ? e : "unknown error");
}

/*
 * sk_is_soname tells if the loaded object h is the object that the
 * dynamic loader finds for soname. With RTLD_NOLOAD, the loader never loads
 * a new object. It looks at the loaded objects before it searches a folder,
 * so when the soname of h matches, it does not search.
 */
static int sk_is_soname(void *h, const char *soname)
{
	void *s = dlopen(soname, RTLD_NOW | RTLD_LOCAL | RTLD_NOLOAD);
	int same = s != NULL && s == h;

	if (s != NULL) {
		dlclose(s);
	}
	return same;
}

sk_lib *sk_open(const char *fw, const char *lib, char *err)
{
	err[0] = '\0';
	if (fw == NULL || fw[0] != '/') {
		snprintf(err, SK_ERRLEN, "the libkrunfw path %s is not absolute", fw ? fw : "(none)");
		return NULL;
	}
	if (lib == NULL || lib[0] != '/') {
		snprintf(err, SK_ERRLEN, "the libkrun path %s is not absolute", lib ? lib : "(none)");
		return NULL;
	}
	sk_lib *k = calloc(1, sizeof *k);
	if (k == NULL) {
		snprintf(err, SK_ERRLEN, "out of memory");
		return NULL;
	}

	/*
	 * libkrun loads its kernel library by the name libkrunfw.so.5. Load
	 * it first by its absolute path. The loader then finds this copy by
	 * its soname, and does not search for the file.
	 */
	k->fw = dlopen(fw, RTLD_NOW | RTLD_LOCAL);
	if (k->fw == NULL) {
		sk_dlerror(err, "libkrunfw", fw);
		free(k);
		return NULL;
	}
	if (!sk_is_soname(k->fw, SK_KRUNFW_SONAME)) {
		snprintf(err, SK_ERRLEN,
			 "libkrun cannot use %s: libkrun finds its kernel library by the name "
			 SK_KRUNFW_SONAME ", and that name does not refer to this file "
			 "(the soname is different, or another " SK_KRUNFW_SONAME " is loaded)",
			 fw);
		dlclose(k->fw);
		free(k);
		return NULL;
	}

	/* libkrun is not closed on an error: a Rust library can fail to
	 * unload cleanly, and the process stops soon. */
	k->krun = dlopen(lib, RTLD_NOW | RTLD_LOCAL);
	if (k->krun == NULL) {
		sk_dlerror(err, "libkrun", lib);
		free(k);
		return NULL;
	}
	for (size_t i = 0; i < sizeof sk_syms / sizeof sk_syms[0]; i++) {
		dlerror();
		void *p = dlsym(k->krun, sk_syms[i].name);
		if (p == NULL) {
			snprintf(err, SK_ERRLEN,
				 "libkrun %s has no function %s: Sandpit needs libkrun 1.19.8 or a "
				 "later 1.x release, built with the BLK and NET features",
				 lib, sk_syms[i].name);
			free(k);
			return NULL;
		}
		memcpy((char *)k + sk_syms[i].off, &p, sizeof p);
	}
	if (!sk_is_soname(k->krun, SK_KRUN_SONAME)) {
		snprintf(err, SK_ERRLEN,
			 "%s is not the libkrun 1.x library: its soname is not " SK_KRUN_SONAME
			 ", or another " SK_KRUN_SONAME " is loaded",
			 lib);
		free(k);
		return NULL;
	}
	return k;
}

const char *sk_kernel_console(void)
{
	return SK_SERIAL_CONSOLE;
}

uintptr_t sk_handle(const sk_lib *k)
{
	return (uintptr_t)k->krun;
}

int32_t sk_init_log(const sk_lib *k, int fd, uint32_t level)
{
	return k->init_log(fd, level, KRUN_LOG_STYLE_NEVER, KRUN_LOG_OPTION_NO_ENV);
}

int32_t sk_create_ctx(const sk_lib *k)
{
	return k->create_ctx();
}

int32_t sk_free_ctx(const sk_lib *k, uint32_t ctx)
{
	return k->free_ctx(ctx);
}

int32_t sk_set_vm_config(const sk_lib *k, uint32_t ctx, uint8_t cpus, uint32_t mib)
{
	return k->set_vm_config(ctx, cpus, mib);
}

int32_t sk_set_agent_vsock(const sk_lib *k, uint32_t ctx, uint32_t port,
			   const char *path, const char **failed)
{
	int32_t rc;

	/*
	 * TSI is off: with no explicit vsock device, libkrun adds one with
	 * TSI when the VM has no network card. TSI would send guest sockets
	 * to the host network and miss the gateway.
	 */
	*failed = "krun_disable_implicit_vsock";
	if ((rc = k->disable_implicit_vsock(ctx)) < 0) {
		return rc;
	}
	*failed = "krun_add_vsock";
	if ((rc = k->add_vsock(ctx, 0)) < 0) {
		return rc;
	}
	/* listen: libkrun listens on path and connects each host connection
	 * to the guest port. */
	*failed = "krun_add_vsock_port2";
	if ((rc = k->add_vsock_port2(ctx, port, path, true)) < 0) {
		return rc;
	}
	*failed = NULL;
	return 0;
}

int32_t sk_set_boot(const sk_lib *k, uint32_t ctx, const char *dir,
		    const uint8_t *init, size_t len, const char **failed)
{
	int32_t rc;

	/* This call must come before the root file system is added. */
	*failed = "krun_disable_implicit_init";
	if ((rc = k->disable_implicit_init(ctx)) < 0) {
		return rc;
	}
	*failed = "krun_add_virtiofs3";
	if ((rc = k->add_virtiofs3(ctx, KRUN_FS_ROOT_TAG, dir, 0, true)) < 0) {
		return rc;
	}
	*failed = "krun_fs_add_overlay_file";
	if ((rc = k->fs_add_overlay_file(ctx, KRUN_FS_ROOT_TAG, SK_INIT_NAME, init, len,
					 SK_INIT_MODE, false)) < 0) {
		return rc;
	}
	*failed = NULL;
	return 0;
}

int32_t sk_add_disk(const sk_lib *k, uint32_t ctx, const char *id,
		    const char *path, bool read_only)
{
	/* Always raw: libkrun must not probe the format of an image that the
	 * guest can write. */
	return k->add_disk3(ctx, id, path, KRUN_DISK_FORMAT_RAW, read_only, false,
			    KRUN_SYNC_RELAXED);
}

int32_t sk_add_share(const sk_lib *k, uint32_t ctx, const char *tag,
		     const char *path, bool read_only)
{
	/*
	 * With LINUX_COMPLETE, libkrun tells the guest kernel to keep the
	 * attributes of a file for 5 seconds. When a host program makes a file
	 * longer in this time, the guest reads the new data only up to the old
	 * size. No function of the API sets this time. With LINUX_SIMPLIFIED,
	 * the time is 0. On Linux, libkrun 1.19 does nothing else with this
	 * value, except that it does not offer ID-mapped mounts to the guest.
	 * The header tells that the files then belong to the process that asks.
	 * That is only so on macOS: src/devices/src/virtio/fs/linux does not
	 * read the value. Check this again before an update of libkrun.
	 */
	return k->add_virtiofs4(ctx, tag, path, 0, read_only, KRUN_SEMANTICS_LINUX_SIMPLIFIED);
}

int32_t sk_add_net(const sk_lib *k, uint32_t ctx, const char *path, int fd,
		   const uint8_t mac[6])
{
	uint8_t m[6];

	memcpy(m, mac, sizeof m);
	return k->add_net_unixgram(ctx, fd >= 0 ? NULL : path, fd, m, 0, 0);
}

int32_t sk_set_console(const sk_lib *k, uint32_t ctx, int fd, const char **failed)
{
	int32_t rc;

	/*
	 * With the implicit console, libkrun uses the standard streams of the
	 * process, and it can set up signal handlers. The serial console
	 * writes the bytes to fd and sets up no signal handler.
	 */
	*failed = "krun_disable_implicit_console";
	if ((rc = k->disable_implicit_console(ctx)) < 0) {
		return rc;
	}
	if (fd >= 0) {
		*failed = "krun_add_serial_console_default";
		if ((rc = k->add_serial_console_default(ctx, -1, fd)) < 0) {
			return rc;
		}
		*failed = "krun_set_kernel_console";
		if ((rc = k->set_kernel_console(ctx, SK_SERIAL_CONSOLE)) < 0) {
			return rc;
		}
	}
	*failed = NULL;
	return 0;
}

int32_t sk_start_enter(const sk_lib *k, uint32_t ctx)
{
	return k->start_enter(ctx);
}
