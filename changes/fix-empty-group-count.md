Bug fixes:
* A group the news server lists with "0 0" (no articles) was given as one
  with 1 article by GROUP and LISTGROUP until the group timeout was over;
  the count is 0 now.
