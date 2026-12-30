Bug fixes:
* POST refuses an article with a header line that starts with a "." (441).
  The news server takes that dot off (dot-stuffing), so it saw headers that
  NewsCache hadn't checked: a client could post to a group that PostTo
  doesn't allow it, repeat a header that may appear once, or pass on its
  own X-NNTP-Posting-Host header.
