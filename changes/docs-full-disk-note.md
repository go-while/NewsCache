Documentation:
* The manual says what a full spool disk does: NewsCache goes on serving
  reads, but a post it would have to queue is refused, a list sent from
  the cache (OVER, XOVER, HDR, XHDR, XPAT) can leave out articles, and a
  prefetch run skips the rest of a block of 10000 article numbers (or
  the whole group) until the next run. SpoolSize is only what
  newscacheclean purges down to; keep enough free space.
