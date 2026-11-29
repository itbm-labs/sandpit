/*
 * fakekrunfw.c is a fake libkrunfw for the tests of package krun. The test
 * builds it with "go env CC" into a shared library with the soname
 * libkrunfw.so.5.
 *
 * The kernel is one page of zero bytes, aligned to a page. A real libkrun
 * accepts it, and then fails to start the VM on a host with no KVM.
 */
#include <stddef.h>
#include <stdint.h>

static char kernel[4096] __attribute__((aligned(4096)));

char *krunfw_get_kernel(uint64_t *load_addr, uint64_t *entry_addr, size_t *size)
{
	*load_addr = 0x1000000;
	*entry_addr = 0x1000000;
	*size = sizeof kernel;
	return kernel;
}

int krunfw_get_version(void)
{
	return 5;
}
