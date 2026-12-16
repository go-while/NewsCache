#ifndef _CrashOrder_h_
#define _CrashOrder_h_

/*
 * The databases are files mapped MAP_SHARED: what a process stored
 * stays when it is killed (SIGKILL, the OOM killer), and the next
 * process reads it. An update of several words must leave a state the
 * next process accepts after every one of its stores.
 *
 * NV_STORE_BARRIER() keeps the compiler from moving the stores before
 * it behind the stores after it (the order in the code is the order in
 * the file).
 *
 * NV_TEST_KILL_POINT(name): in a build with
 * -DNEWSCACHE_TEST_KILL_POINTS, the process ends at once (_exit(137),
 * no cleanup, like SIGKILL) when NEWSCACHE_TEST_KILL_AT is name; the
 * checks use it to stop an update between two stores. Nothing in a
 * normal build.
 */

#if defined(__GNUC__)
#define NV_STORE_BARRIER() __asm__ __volatile__("" ::: "memory")
#else
#define NV_STORE_BARRIER() do { } while (0)
#endif

#ifdef NEWSCACHE_TEST_KILL_POINTS
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#define NV_TEST_KILL_POINT(name) do { \
	const char *nv_kill_at_ = getenv("NEWSCACHE_TEST_KILL_AT"); \
	if (nv_kill_at_ && strcmp(nv_kill_at_, (name)) == 0) \
		_exit(137); \
} while (0)
#else
#define NV_TEST_KILL_POINT(name) do { } while (0)
#endif

#endif
