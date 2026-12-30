Bug fixes:
* updatenews -g could stop at an article whose headers have no end, in
  every run, and didn't fetch the rest of its block of up to 10000 numbers. It
  leaves only that article out now.
