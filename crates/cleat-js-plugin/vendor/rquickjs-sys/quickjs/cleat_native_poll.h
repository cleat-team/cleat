/* cleat#4182: count native work so the interrupt handler is reached after a bounded amount of it.
   Included by quickjs.c, libregexp.c, libunicode.c and dtoa.c AFTER every system header.
   Every iteration of every C `for` and `while` loop adds one tick, and the mem* functions add one tick per
   2^CLEAT_BYTE_SHIFT bytes. quickjs.c polls the interrupt handler at the next bytecode tick once the count reaches
   CLEAT_NATIVE_TICK_LIMIT. Nothing here is visible to JavaScript. */
#ifndef CLEAT_NATIVE_POLL_H
#define CLEAT_NATIVE_POLL_H
#include <stdint.h>
#include <stddef.h>
#include <string.h>
#ifdef CLEAT_NATIVE_POLL
extern uint32_t cleat_native_ticks;
#ifndef CLEAT_NATIVE_TICK_LIMIT
#define CLEAT_NATIVE_TICK_LIMIT (1u << 12)
#endif
#define CLEAT_BYTE_SHIFT 6
#define CLEAT_TICK() ((void)(cleat_native_ticks++))
/* A step with no loop of its own (one sort comparison, one JSON.stringify value) is charged a fixed amount: it costs far
   more fuel than one loop iteration does. */
#define CLEAT_CHARGE(n) ((void)(cleat_native_ticks += (n)))
#define CLEAT_OR_NATIVE_DUE || unlikely(cleat_native_ticks >= CLEAT_NATIVE_TICK_LIMIT)
static inline void cleat_charge_bytes(size_t n) { cleat_native_ticks += (uint32_t)(n >> CLEAT_BYTE_SHIFT); }
static inline void *cleat_memcpy(void *d, const void *s, size_t n) { cleat_charge_bytes(n); return (memcpy)(d, s, n); }
static inline void *cleat_memmove(void *d, const void *s, size_t n) { cleat_charge_bytes(n); return (memmove)(d, s, n); }
static inline void *cleat_memset(void *d, int c, size_t n) { cleat_charge_bytes(n); return (memset)(d, c, n); }
static inline int cleat_memcmp(const void *a, const void *b, size_t n) { cleat_charge_bytes(n); return (memcmp)(a, b, n); }
static inline void *cleat_memchr(const void *s, int c, size_t n) { cleat_charge_bytes(n); return (memchr)(s, c, n); }
#define memcpy cleat_memcpy
#define memmove cleat_memmove
#define memset cleat_memset
#define memcmp cleat_memcmp
#define memchr cleat_memchr
#define for(...) for (__VA_ARGS__) if (CLEAT_TICK(), 0) {} else
#define while(...) while ((CLEAT_TICK(), (__VA_ARGS__)))
#else
#define CLEAT_TICK() ((void)0)
#define CLEAT_CHARGE(n) ((void)0)
#define CLEAT_OR_NATIVE_DUE
#endif
#endif
