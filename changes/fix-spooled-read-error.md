Bug fixes:
* When the disk failed while updatenews read an article waiting to be
  posted, the part it had read was posted and the article removed from the
  spool. It goes to .badArticles whole now. (Not with libc++, as on
  FreeBSD and macOS, which reports a read error as the end of the file.)
