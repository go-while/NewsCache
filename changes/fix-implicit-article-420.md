Bug fixes:
- ARTICLE, HEAD, BODY, STAT and HDR without an article number answered
  423 when the current article no longer existed; they answer 420 now
  (RFC 3977 6.2.1.2, 8.5.2). 423 stays for a number the client gave.
