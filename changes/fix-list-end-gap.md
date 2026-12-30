Bug fixes:
* When another session made a group's cached range end earlier while XOVER,
  OVER, XHDR, HDR or XPAT was being answered (or LISTGROUP, where the news
  server has none with a range), the articles behind it were left out and
  the list ended as if complete. They come from the news server now.
