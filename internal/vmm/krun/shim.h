/*
 * shim.h is the C interface between package krun and libkrun.
 *
 * The shim loads libkrunfw and libkrun at run time with dlopen. It never
 * links against them. Each function below makes one or more libkrun calls
 * with fixed arguments where a free choice would weaken the isolation: the
 * vsock device never has TSI, disk images are always raw, and the boot
 * folder is always read-only.
 *
 * Each sk_ function returns the libkrun result: zero or more on success, a
 * negative error number on failure. A function that makes more than one
 * call sets *failed to the name of the call that failed.
 */
#ifndef SANDPIT_KRUN_SHIM_H
#define SANDPIT_KRUN_SHIM_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

/* The sonames that libkrun 1.x and its kernel library have. */
#define SK_KRUN_SONAME "libkrun.so.1"
#define SK_KRUNFW_SONAME "libkrunfw.so.5"

/* SK_ERRLEN is the size of the error buffer of sk_open. */
#define SK_ERRLEN 512

typedef struct sk_lib sk_lib;

/*
 * sk_open loads libkrunfw from the absolute path fw, then libkrun from the
 * absolute path lib, with RTLD_NOW | RTLD_LOCAL. It refuses a relative
 * path, so the dynamic loader never searches LD_LIBRARY_PATH or other
 * folders. It resolves all libkrun functions that Sandpit uses, and it
 * reports a missing one by name.
 *
 * On failure it returns NULL and writes a message to err (SK_ERRLEN bytes).
 */
sk_lib *sk_open(const char *fw, const char *lib, char *err);

/* sk_kernel_console returns the name of the serial kernel console:
 * ttyS0 on x86-64, ttyAMA0 on Arm64. */
const char *sk_kernel_console(void);

/* sk_handle returns the dlopen handle of libkrun, to tell copies apart. */
uintptr_t sk_handle(const sk_lib *k);

/* sk_init_log sends the libkrun log to fd. The environment cannot change
 * the settings. libkrun allows one call for each process. */
int32_t sk_init_log(const sk_lib *k, int fd, uint32_t level);

int32_t sk_create_ctx(const sk_lib *k);
int32_t sk_free_ctx(const sk_lib *k, uint32_t ctx);
int32_t sk_set_vm_config(const sk_lib *k, uint32_t ctx, uint8_t cpus, uint32_t mib);

/*
 * sk_set_agent_vsock turns off the implicit vsock device, and with it TSI,
 * then adds a vsock device with no TSI features. It then maps the guest
 * port to the Unix socket path, on which libkrun listens.
 */
int32_t sk_set_agent_vsock(const sk_lib *k, uint32_t ctx, uint32_t port,
                           const char *path, const char **failed);

/*
 * sk_set_boot turns off the implicit init of libkrun, shows dir read-only
 * as the root file system, and adds init (len bytes, mode 0755) as
 * /init.krun. The init memory must stay valid while the VM runs.
 */
int32_t sk_set_boot(const sk_lib *k, uint32_t ctx, const char *dir,
                    const uint8_t *init, size_t len, const char **failed);

/* sk_add_disk adds a raw disk image, with the host cache and flush. */
int32_t sk_add_disk(const sk_lib *k, uint32_t ctx, const char *id,
                    const char *path, bool read_only);

/* sk_add_share adds a virtio-fs folder with no DAX window. */
int32_t sk_add_share(const sk_lib *k, uint32_t ctx, const char *tag,
                     const char *path, bool read_only);

/*
 * sk_add_net adds a virtio-net card on a SOCK_DGRAM Unix socket: the
 * descriptor fd, or the path when fd is -1. The card has no offload
 * features, so each frame is a plain Ethernet frame.
 */
int32_t sk_add_net(const sk_lib *k, uint32_t ctx, const char *path, int fd,
                   const uint8_t mac[6]);

/*
 * sk_set_console turns off the implicit console, so that libkrun does not
 * take the standard streams of the process. When fd is 0 or more, it adds a
 * serial console that writes to fd, and makes it the kernel console.
 */
int32_t sk_set_console(const sk_lib *k, uint32_t ctx, int fd, const char **failed);

/* sk_start_enter starts the VM. It returns only on an error. */
int32_t sk_start_enter(const sk_lib *k, uint32_t ctx);

#endif
