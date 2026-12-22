Bug fixes:
- `updatenews -g` goes on after an article it can't get because it is
  larger than `MaxArticleSize` or the news server refuses it. Such an
  article ended the prefetch of its step of 10000 numbers in every run, so
  the newer articles there were never prefetched.
