Bug fixes:
* A stored article that turned out to be unreadable (no Message-ID, or
  text NewsCache cannot parse as an article) was dropped from the
  spool, but its block of 10000 article numbers stayed marked as
  synchronized: XOVER, XHDR, XPAT and HDR left it out, NEXT and LAST
  skipped it, and STAT by number answered 423, until the group timeout
  ran out, although the news server still had it. Dropping it now
  clears the block's mark too, so in a cached group the next such
  request synchronizes the block with the news server again.
