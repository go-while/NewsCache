#include<ctype.h>
#include<sys/stat.h>
#include<sys/types.h>
#include<fcntl.h>
#include<stdio.h>
#include<utime.h>
#include<unistd.h>
#include<string.h>
#include<strings.h>
#include<errno.h>

#include<vector>
#include<sstream>

#include"Logger.h"
#include"Error.h"
#include"CrashOrder.h"
#include"NVNewsgroup.h"
#include"History.h"
#include"sockstream.h"

using namespace std;

/* Structure of a record of the NVArray
 * 4 Bytes ... Size of record (s)
 * s Bytes ... The record itself
 *
 * Structure of a record
 * 1 Byte ... Type of information (overview,article,bigarticle)
 * n Bytes ... Article/Overviewrecord, including trailing \0
 */

#ifdef ENABLE_ASSERTIONS
void NVNewsgroup::testdb(void)
{
	//  VERB(slog.p(Logger::Debug) << "NVNewsgroup::testdb()\n"); 
	char *data;
	size_t szdata;
	unsigned long f, i, l;
//   Article *art=NULL;
	int corr = 0;

	NVArray::lock(NVcontainer::ShrdLock);
	NVArray::getsize(&f, &l);
	for (i = f; i <= l; i++) {
		NVArray::sget(i, &data, &szdata);
		if (data && *data != overview && *data != article
		    && *data != bigarticle) {
			corr++;
		}
	}
	if (corr) {
		slog.
		    p(Logger::
		      Alert) << "NVNewsgroup::testdb: Oops, " << corr <<
		    " errors found in database!\n";
	}
	NVArray::lock(NVcontainer::UnLock);
}
#endif

void NVNewsgroup::sprintover(ostream & os, artnum_t nbr)
{
	char *data;
	size_t szdata;
	unsigned long f, l;
	string over;

	NVArray::getsize(&f, &l);
	if (f <= nbr && nbr <= l) {
		NVArray::sget(nbr, &data, &szdata);
		if (data) {
			if (*data == article) {
				Article *art;
				//FIX! This is inefficient!
				//FIX! The article is copied and all the overview data is copied 
				//FIX! again. We should allow Articles to use externally provided 
				//FIX! memory (eg. memory from the NVNewsgroup).
				// szdata ... Size of article+1 including the trailing \0
				art =
				    new Article(nbr, data + sizeof(char),
						szdata - sizeof(char) - 1);
				bool bad = false;
				try {
					_OverviewFormat->convert(*art, over);
				}
				catch(const InvalidArticleError & e) {
					bad = true;
				}
				delete art;
				if (bad)
					dropbad(nbr, string(data, szdata));
				else
					os << over << "\r\n";
			} else if (*data == bigarticle
				   || *data == overview) {
				const char *o = data + sizeof(char);
				if (strchr(o, '\r')) {
					over = o;
					scrub_over(over);
					os << over << "\r\n";
				} else
					os << o << "\r\n";
			} else {
				// Oops, inconsistent
				VERB(slog.
				     p(Logger::
				       Alert) <<
				     "NVN::sprintover(...): inconsistent newsgroup database!\n");
			}
		}
	}
}

#define SYNC_MAGIC 0x31434e5953434e4eULL	/* "NNCSYNC1" */

static inline artnum_t chunk_start(artnum_t i)
{
	return i / OVERVIEW_CHUNK * OVERVIEW_CHUNK;
}

NVNewsgroup::SyncHdr *NVNewsgroup::synchdr(void)
{
	size_t sz;
	SyncHdr *h = (SyncHdr *) sextra(&sz);

	if (!h || sz < sizeof(SyncHdr) || h->magic != SYNC_MAGIC ||
	    h->chunk != OVERVIEW_CHUNK || h->first != arrfst / OVERVIEW_CHUNK ||
	    h->n != arrlst / OVERVIEW_CHUNK - arrfst / OVERVIEW_CHUNK + 1 ||
	    sz < sizeof(SyncHdr) + h->n * sizeof(SyncEnt))
		return NULL;
	return h;
}

// (the definition for a compiler before C++17)
const uint64_t NVNewsgroup::SYNC_RETRY;

// The synchronization entry of chunk c (numbers c*OVERVIEW_CHUNK...);
// returns 0 and a zero entry if there is none.
int NVNewsgroup::getsync(artnum_t c, SyncEnt * e)
{
	SyncHdr *h = synchdr();

	if (h && h->first <= c && c - h->first < h->n) {
		*e = syncents(h)[c - h->first];
		return 1;
	}
	e->time = e->through = 0;
	return 0;
}

void NVNewsgroup::setsync(artnum_t c, uint64_t time, artnum_t through)
{
	SyncHdr *h = synchdr();

	if (!h && arrfst <= arrlst) {
		// an index of an older version: add the entries
		resize_index(arrfst, arrlst);
		h = synchdr();
	}
	if (h && h->first <= c && c - h->first < h->n) {
		SyncEnt *e = &syncents(h)[c - h->first];
		e->time = time;
		e->through = through;
	}
}

// The news server's last article number when the index was last
// updated (older versions: the end of the index), 0 if unknown.
artnum_t NVNewsgroup::knownlast(void)
{
	SyncHdr *h = synchdr();

	if (h && h->glast)
		return h->glast;
	return arrfst <= arrlst ? arrlst : 0;
}

void NVNewsgroup::setknownlast(artnum_t l)
{
	SyncHdr *h = synchdr();

	if (!h) {
		if (arrfst > arrlst)
			return;
		resize_index(arrfst, arrlst);
		if (!(h = synchdr()))
			return;
	}
	h->glast = l;
}

// The Message-ID of the record data (type byte first), "" if none.
std::string NVNewsgroup::recordmsgid(const char *data, size_t szdata)
{
	try {
		if (*data == article) {
			Article art(0, data + sizeof(char),
				    szdata - sizeof(char) - 1);
			return art.getfield("Message-ID:");
		}
		if (*data == bigarticle || *data == overview)
			return _OverviewFormat->getfield(data + sizeof(char),
							 "Message-ID:", 0);
	}
	catch(...) {
	}
	return "";
}

// A stored article (an inline record) whose text doesn't parse: no
// Message-ID, or what the news server sent isn't an article. The record
// itself passed sget's checks, so the file is sound: only this article
// goes, not the whole group (corrupt), and it is fetched again when it is
// asked for. Takes the exclusive lock, nested in the caller's: pointers
// into the database must be taken again afterwards. The shared lock is
// dropped during the upgrade: only remove the record if it still matches
// the bad copy, not an article another process stored in the meantime.
void NVNewsgroup::dropbad(artnum_t nbr, const string &bad)
{
	unsigned long f, l;
	char *data;
	size_t szdata;

	NVLock guard(*this, NVcontainer::ExclLock);
	NVArray::getsize(&f, &l);
	if (f <= nbr && nbr <= l) {
		NVArray::sget(nbr, &data, &szdata);
		if (data && *data == article && szdata == bad.size() &&
		    memcmp(data, bad.data(), szdata) == 0) {
			slog.p(Logger::Warning) << name() << ": stored article " << nbr
			    << " unreadable, dropped\n";
			std::string id = recordmsgid(data, szdata);
			NVArray::sdel(nbr - arrfst);
			// Its chunk's mark goes too, so the next list fetches
			// the chunk again; marked, the chunk would serve the
			// article as absent until the group timeout ran out.
			SyncEnt e;
			artnum_t c = nbr / OVERVIEW_CHUNK;
			if (getsync(c, &e) && e.through >= nbr)
				setsync(c, 0, 0);
			if (!id.empty() && History::enabled() && is_named_file(true)) {
				try {
					History::remove(id.c_str(), name(), nbr);
				}
				catch(...) {
				}
			}
		}
	}
	guard.release();
}

// Frees the records of [f,l] in the index, and the .art files of big
// articles; their entries go from the history. Needs the exclusive lock.
void NVNewsgroup::freerange(unsigned long f, unsigned long l)
{
	char fn[MAXPATHLEN];
	unsigned long i;

	if (arrfst > arrlst)
		return;
	if (f < arrfst)
		f = arrfst;
	if (l > arrlst)
		l = arrlst;
	// The cleaner and corruption recovery take this same database's
	// exclusive lock to retire it. Its records may still be freed
	// after that, but its external files and history names are now
	// owned by the replacement database.
	bool named = is_named_file(true);
	HistoryBatch hb;
	for (i = f; i <= l; i++) {
		nvoff_t *slot = &arrtab[i - arrfst];
		if (*slot) {
			char *data;
			size_t szdata;

			NVArray::sget(i, &data, &szdata);	// (checks the record)
			if (named && History::enabled()) {
				std::string id = recordmsgid(data, szdata);
				if (!id.empty())
					History::remove(id.c_str(), name(), i);
			}
			if (named && *data == bigarticle) {
				artfile(fn, sizeof(fn), i);
				unlink(fn);
			}
			// out of the index first, then freed: a process
			// killed in between leaks the block, not an index
			// entry pointing at a freed one
			nvoff_t o = *slot;
			*slot = 0;
			NV_STORE_BARRIER();
			NV_TEST_KILL_POINT("record-free");
			nvfree(o);
		}
		if (i == l)
			break;
	}
}

// Sets the index to [f,l] (f <= l): drops the records outside, keeps
// the ones inside and the synchronization entries of their chunks.
// When it throws (no room for the new table), the old index stays,
// without the records outside [f,l], and the chunks that held any of
// them have no entry. Needs the exclusive lock.
void NVNewsgroup::resize_index(unsigned long f, unsigned long l)
{
	VERB(slog.p(Logger::Debug) << "NVNewsgroup::resize_index(" << f
	     << "," << l << ")\n");
	uint64_t first = f / OVERVIEW_CHUNK;
	uint64_t n = l / OVERVIEW_CHUNK - first + 1, k;
	artnum_t glast = knownlast();
	std::vector < SyncEnt > ents(n);
	SyncHdr *h;
	size_t sz;

	for (k = 0; k < n; k++)
		ents[k].time = ents[k].through = 0;
	if ((h = synchdr()) != NULL) {
		SyncEnt *e = syncents(h);
		for (k = 0; k < h->n; k++) {
			uint64_t c = h->first + k;
			if (first <= c && c - first < n)
				ents[c - first] = e[k];
			// The records below f and above l are freed before
			// the new table is allocated, which can fail (disk
			// full): the old index then stays without them. So
			// their chunks lose their entries in the old table
			// first; left there, an entry vouched for its chunk
			// until the group timeout ran out, and the missing
			// records were served as absent ("." without them,
			// 423). ents keeps them for the new table. (A header
			// means arrfst <= arrlst.)
			if ((arrfst < f && c <= (f - 1) / OVERVIEW_CHUNK) ||
			    (l < arrlst && c >= (l + 1) / OVERVIEW_CHUNK))
				e[k].time = e[k].through = 0;
		}
	}
	// A saved first-chunk mark covers only the old index. Growing down
	// within that chunk introduces numbers it never covered (or records
	// that were expired), so the chunk must be fetched again.
	if (arrfst <= arrlst && f < arrfst && arrfst % OVERVIEW_CHUNK) {
		uint64_t c = arrfst / OVERVIEW_CHUNK;
		if (first <= c && c - first < n)
			ents[c - first].time = ents[c - first].through = 0;
	}
	if (arrfst <= arrlst) {
		if (arrfst < f)
			freerange(arrfst, f - 1);
		if (l < arrlst)
			freerange(l + 1, arrlst);
	}
	// (the memory may move, h is invalid from here)
	NVArray::ssetsize(f, l, sizeof(SyncHdr) + n * sizeof(SyncEnt));
	h = (SyncHdr *) sextra(&sz);
	h->magic = SYNC_MAGIC;
	h->chunk = OVERVIEW_CHUNK;
	h->first = first;
	h->n = n;
	h->glast = glast;
	memcpy(syncents(h), &ents[0], n * sizeof(SyncEnt));
}

// Drops every record and synchronization entry, keeps the index range.
void NVNewsgroup::clearindex(void)
{
	SyncHdr *h;

	if (arrfst > arrlst)
		return;
	freerange(arrfst, arrlst);
	if ((h = synchdr()) != NULL)
		memset(syncents(h), 0, h->n * sizeof(SyncEnt));
}

// Limits [f,l] to the group's article numbers; 0 if nothing is left.
int NVNewsgroup::clamp(artnum_t * f, artnum_t * l)
{
	artnum_t gf, gl;

	getsize(&gf, &gl);
	if (*f < gf)
		*f = gf;
	if (*f == 0)
		*f = 1;
	if (*l > gl)
		*l = gl;
	return *f <= *l;
}

// Whether an index of [lo,hi] is larger than it may be. It starts at a
// chunk's first number, so that a group that grows doesn't move it for each
// new article, and still holds the newest MAX_INDEX_SPAN numbers: up to a
// chunk less one number more. (It started at the next chunk, and up to 9999
// of those numbers were never cached, nor prefetched by updatenews.)
static inline bool index_too_large(artnum_t lo, artnum_t hi)
{
	return hi - lo + 1 > MAX_INDEX_SPAN + OVERVIEW_CHUNK - 1;
}

/*
 * Makes the index cover as much of [f,l] (already clamped) as it may:
 * the newest MAX_INDEX_SPAN numbers (see index_too_large). Returns the first
 * covered number (everything from there to l is covered), or 0 if no
 * part is: numbers below the index that are far from it are served
 * from the news server without caching, rather than growing the index
 * across a large gap.
 */
artnum_t NVNewsgroup::cover(artnum_t f, artnum_t l)
{
	artnum_t want = f, gf = _ghave ? _gfirst : 0, r;
	unsigned long lo, hi;

#if ULONG_MAX < 0xffffffffffffffffULL
	// The spool's index holds unsigned longs, 32 bits here.
	if (l > ULONG_MAX)
		return 0;
#endif
	if (l - f + 1 > MAX_INDEX_SPAN)
		want = l - MAX_INDEX_SPAN + 1;

	NVLock guard(*this, NVcontainer::ExclLock);	// (resize_index allocates)
	if (!is_named_file(true))
		return 0;	// a retired index no longer covers live requests
	// (knownlast: this session's _glast can be older. An
	// index above it alone is another session's, of newer articles: a read
	// of an old number threw it away with all its articles)
	if (arrfst > arrlst || arrlst < gf ||
	    (_ghave && arrfst > _glast && arrfst > knownlast())) {
		// no index yet, or none with anything of the group in it
		lo = chunk_start(want);
		hi = l;
	} else {
		artnum_t span = arrlst - arrfst + 1, gap, need;

		lo = arrfst;
		hi = arrlst;
		if (l > hi) {
			gap = want > hi ? want - hi - 1 : 0;
			need = l - want + 1;
			if (gap > span && gap > need && gap > OVERVIEW_CHUNK) {
				// new articles far above the cached ones: start
				// over with the new ones, the old ones go
				lo = chunk_start(want);
			}
			hi = l;
		}
		if (want < lo) {
			gap = l < lo ? lo - l - 1 : 0;
			need = l - want + 1;
			if (gap > span && gap > need && gap > OVERVIEW_CHUNK) {
				// far below the cached part: not cached
				return 0;
			}
			// grow downwards by at least the current size, so that
			// reading backwards doesn't copy the index each time
			artnum_t nlo = want;
			span = hi - lo + 1;
			if (lo > span && lo - span < nlo)
				nlo = lo - span;
			lo = chunk_start(nlo);
		}
	}
	if (lo < gf)
		lo = gf;
	if (index_too_large(lo, hi))
		lo = chunk_start(hi - MAX_INDEX_SPAN + 1);
	if (lo != arrfst || hi != arrlst || !synchdr())
		resize_index(lo, hi);
	r = 0;
	if (arrfst <= l && l <= arrlst)
		r = f < arrfst ? arrfst : f;
	return r;
}

/*
 * The group's range on the news server is [f,l]. Records below f are
 * dropped (expired), and above l (renumbered). The index doesn't grow
 * here; cover does that when a client asks for articles.
 */
void NVNewsgroup::setsize(artnum_t f, artnum_t l)
{
	VERB(slog.
	     p(Logger::
	       Debug) << "NVNewsgroup::setsize(" << f << "," << l <<
	     ")\n");
	unsigned long lo, hi;

	_gfirst = f;
	_glast = l;
	_ghave = 1;

	NVLock guard(*this, NVcontainer::ExclLock);	// (resize_index allocates)
	// An offline group and a cached group share the same index. When
	// either drops the newest records, their synchronization must end
	// at l too, so an online refresh fetches them if the range recovers.
	artnum_t previous = knownlast();
	if (l < previous && arrfst <= arrlst) {
		if (l < arrfst) {
			slog.p(Logger::Notice) << name()
			    << ": the news server's last article number went "
			    << "down from " << previous << " to " << l
			    << ", below the cached articles: dropping them\n";
		} else {
			SyncEnt e;
			artnum_t c = l / OVERVIEW_CHUNK;
			if (getsync(c, &e) && e.through > l)
				setsync(c, e.time, l);
		}
	}
	if (arrfst <= arrlst) {
		lo = arrfst;
		hi = arrlst;
		if (f > lo)
			lo = f > ULONG_MAX ? ULONG_MAX : f;
		if (l < hi)
			hi = l;
		if (lo > hi || f > l) {
			// nothing of the group in the index any more
			clearindex();
		} else {
			if (index_too_large(lo, hi)) {
				// an index of an older version, which covered
				// the whole group: keep the newest part
				lo = chunk_start(hi - MAX_INDEX_SPAN + 1);
			}
			// The new table may not fit (disk full): the old
			// index stays as it is (resize_index), the group is
			// read all the same, and cover_safe passes the
			// articles on. Not when the file couldn't be mapped
			// again (mem_p NULL): that goes to the caller.
			if (lo != arrfst || hi != arrlst) {
				try {
					resize_index(lo, hi);
				}
				catch(const SystemError & e) {
					if (!mem_p)
						throw;
					slog.p(Logger::Error) << name()
					    << ": the spool's index can't be "
					    << "resized, keeping it\n";
					e.print();
				}
			}
		}
	}
	// Record the advertised high in an existing synchronization header.
	// A legacy index without one can wait until its next resize.
	SyncHdr *h = synchdr();
	if (h && h->glast != l)
		h->glast = l;
}

bool NVNewsgroup::spooled(artnum_t nbr)
{
	char *data;
	size_t szdata;
	unsigned long f, l;
	bool r = false;

	NVArray::lock(NVcontainer::ShrdLock);
	try {
		NVArray::getsize(&f, &l);
		if (nbr >= f && nbr <= l) {
			NVArray::sget(nbr, &data, &szdata);
			if (data && *data == article) {
				r = true;
			} else if (data && *data == bigarticle) {
				char fn[MAXPATHLEN];
				struct stat st;
				artfile(fn, sizeof(fn), nbr);
				r = is_named_file(true) && stat(fn, &st) == 0;
			}
		}
	}
	catch(...) {
		NVArray::lock(NVcontainer::UnLock);
		throw;
	}
	NVArray::lock(NVcontainer::UnLock);
	return r;
}

bool NVNewsgroup::lookup_stored(artnum_t nbr, stored_copy & got)
{
	char *data;
	size_t szdata;
	unsigned long f, l;

	NVArray::getsize(&f, &l);
	if (nbr < f || nbr > l)
		return true;
	NVArray::sget(nbr, &data, &szdata);
	if (!data || !is_named_file(true))
		return true;
	if (*data == article) {
		// szdata ... Size of article including type and the trailing \0
		got.art = new Article(nbr, data + sizeof(char),
				      szdata - sizeof(char) - 1);
		got.from_spool = true;
		// Every stored article has a Message-ID; one without, or that
		// doesn't parse, goes and is fetched again (see dropbad).
		bool ok = false;
		try {
			ok = !got.art->getfield("Message-ID:").empty();
		}
		catch(const Error & e) {
		}
		if (ok)
			return false;
		delete got.art;
		got.art = NULL;
		got.from_spool = false;
		dropbad(nbr, string(data, szdata));
		return true;
	}
	if (*data == bigarticle) {
		// The article's own file. One that can't be opened (gone, or no
		// file descriptor left) or that is empty or has no Message-ID (a
		// write that failed in an older version, kept on a full disk)
		// can't be served: the article comes from the news server, and
		// the file goes.
		//
		// setarticle replaces a file only with a whole one, but older
		// versions wrote it in place, and a crash or power cut could cut
		// it off. Every line NewsCache writes ends with a line end, and
		// an article has an empty line after its header. A file without
		// either was cut off: the article is fetched again. When the
		// news server no longer has it, the copy is served as it is,
		// with a warning; it is kept until a whole one can be stored (it
		// may be the only copy left). A file cut right after a line end
		// in the body can't be told from a whole one.
		char fn[MAXPATHLEN];
		ifstream fs;

		artfile(fn, sizeof(fn), nbr);
		fs.open(fn, ios::in | ios::binary);
		if (!fs.good())
			return true;
		ostringstream raw;
		raw << fs.rdbuf();
		string text = raw.str();
		fs.close();
		bool complete = !text.empty() && text[text.size() - 1] == '\n';
		// (readtext drops a last line without its line end)
		if (!complete)
			text += "\r\n";
		istringstream is(text);
		Article *a = new Article(nbr);
		bool ok = false;
		try {
			a->read(is);
			ok = a->length() > 0 &&
			    !a->getfield("Message-ID:").empty();
		}
		catch(const Error & e) {
		}
		if (ok && complete && !strstr(a->c_str(), "\r\n\r\n"))
			complete = false;
		if (ok && complete) {
			got.art = a;
			got.from_spool = true;
			return false;
		}
		if (ok) {
			slog.p(Logger::Warning) << fn
			    << ": cut off, fetching the article again\n";
			// served only if the article cannot be fetched
			got.art = a;
			got.from_spool = true;
			got.cut_off = true;
			got.cut_off_fn = fn;
			return true;
		}
		delete a;
		slog.p(Logger::Warning) << fn
		    << ": empty or unreadable, fetching the article again\n";
		unlink(fn);
		return true;
	}
	return true;
}

Article *NVNewsgroup::getarticle(artnum_t nbr)
{
	VERB(slog.
	     p(Logger::
	       Debug) << "NVNewsgroup::getarticle(" << nbr << ")\n");
	stored_copy got;
	bool fetch;

	// The lookup is under the shared lock; the article itself, when it has
	// to come from the news server, is fetched with the lock released: a
	// fetch can take ReadTimeout (300 s by default) and the exclusive lock
	// - storing an article or an overview record, a resize - must not wait
	// for a news server. storearticle() takes the lock itself, and
	// setarticle() re-checks the range there, so a record that changed
	// meanwhile is handled when the article is stored.
	try {
		NVLock guard(*this, NVcontainer::ShrdLock);
		fetch = lookup_stored(nbr, got);
	}
	catch(...) {
		delete got.art;
		throw;
	}

	Article *art = got.art;
	bool from_spool = got.from_spool;

	if (fetch) {
		Article *fresh = NULL;
		try {
			fresh = retrievearticle(nbr);
		}
		catch(const CorruptDBError &) {
			delete art;
			throw;
		}
		catch(const Error & e) {
			if (!got.cut_off) {
				delete art;
				throw;
			}
			slog.p(Logger::Warning)
			    << got.cut_off_fn << ": cannot fetch the article: "
			    << e._errtext << "\n";
		}
		if (fresh) {
			delete art;
			art = fresh;
			from_spool = false;
			try {
				storearticle(art);
			}
			catch(...) {
				delete art;
				throw;
			}
		} else if (got.cut_off) {
			// the news server doesn't have it: serve the copy, keep it
			slog.p(Logger::Warning) << got.cut_off_fn
			    << ": not available from the news server, the"
			    " cut-off copy is served\n";
		}
	}

	if (art && from_spool && History::enabled()) {
		try {
			string id = art->getfield("Message-ID:");
			// An indexed article needs no write. Wait for the history
			// shard without blocking changes to the group's database.
			if (!History::has_location(id.c_str(), name())) {
				// An older spool can be missing history. Backfill only
				// while this database is still the named one.
				NVLock guard(*this, NVcontainer::ShrdLock);
				if (is_named_file(true))
					History::note(id.c_str(), name(), nbr);
			}
		}
		catch(...) {
		}
	}
	return art;
}

// Stores an article fetched for a client, when there is room: without
// (disk full, ...) the client gets it all the same, and it is fetched
// again next time.
void NVNewsgroup::storearticle(Article * art)
{
	try {
		setarticle(art);
	}
	catch(const SystemError & e) {
		slog.p(Logger::Error) << "cannot store article " << art->getnbr()
		    << " of " << name() << " in the spool\n";
		e.print();
	}
}

void NVNewsgroup::setarticle(Article * art)
{
	unsigned long f, l;
	artnum_t nbr;

	VERB(slog.p(Logger::Debug) << "NVNewsgroup::setarticle(*art(nbr="
	     << art->getnbr() << "))\n");
	ASSERT2(testdb());

	nbr = art->getnbr();
	// getarticle serves no stored article without a Message-ID: such
	// an article is passed on, not stored
	bool hasid = false;
	try {
		hasid = !art->getfield("Message-ID:").empty();
	}
	catch(const Error & e) {
	}
	if (!hasid) {
		slog.p(Logger::Notice) << name() << ": article " << nbr
		    << " has no Message-ID, not stored\n";
		return;
	}
	NVLock guard(*this, NVcontainer::ExclLock);	// (nvalloc may throw)
	require_named();
	NVArray::getsize(&f, &l);
	if (f <= nbr && nbr <= l) {
		char *data;
		size_t szdata;
		unsigned long i;

		i = nbr - arrfst;
		NVArray::sget(nbr, &data, &szdata);
		if (art->length() <= 15360) {
			// Article smaller/equal 15k => Store article in NewsgroupDB
			// (the new block first: without space the old record
			// stays as it is). The record is written whole before
			// the index points at it, and the old one freed after
			// (CrashOrder.h): a process killed in between leaves
			// one of the two records in the index, at worst a
			// leaked block; the index pointed at a freed or
			// half-written block, and the next reader moved the
			// group's database aside.
			nvoff_t x, old = data ? arrtab[i] : 0;
			szdata = art->length() + 1 + sizeof(char);
			x = nvalloc(szdata + sizeof(unsigned long));
			data = mem_p + x;
			*((unsigned long *) data) = szdata;
			data += sizeof(unsigned long);
			*data = article;
			memcpy(data + sizeof(char), art->c_str(),
			       art->length() + 1);
			NV_STORE_BARRIER();
			arrtab[i] = x;
			NV_STORE_BARRIER();
			NV_TEST_KILL_POINT("record-replace");
			if (old)
				nvfree(old);
			ASSERT2(testdb());
		} else if (art->length() > 15360) {
			// Article bigger 15k => Store externally
			// (a stored article's record goes after the new
			// one is allocated, as above)
			nvoff_t old = 0;
			if (data && *data != overview
			    && *data != bigarticle) {
				old = arrtab[i];
				data = NULL;
			}
			if (!data) {
				string over;
				nvoff_t x;
				_OverviewFormat->convert(*art, over);
				szdata = over.length() + 1 + sizeof(char);
				x = nvalloc(szdata +
					    sizeof(unsigned long));
				data = mem_p + x;
				*((unsigned long *) (data)) = szdata;
				data += sizeof(unsigned long);
				memcpy(data + sizeof(char), over.c_str(),
				       over.length() + 1);
				*data = overview;
				NV_STORE_BARRIER();	// (whole, then indexed)
				arrtab[i] = x;
				NV_STORE_BARRIER();
			}
			if (old)
				nvfree(old);
			// The file is written under a temporary name, made
			// durable (fsync) and renamed over the article's file,
			// and the directory is synced; only then does the
			// record say bigarticle. A crash, a
			// power cut or a failed write (disk full, ...) leaves
			// the record and the file as they were: a bigarticle
			// record never names a cut-off file, and a stored copy
			// stays until a whole one replaces it. (Written in
			// place, a crash left a cut-off file; a failed write
			// removed the copy that was there.)
			char fn[MAXPATHLEN], tmp[MAXPATHLEN];
			artfile(fn, sizeof(fn), nbr);
			// (the constructor leaves room for the suffix)
			if (snprintf(tmp, sizeof(tmp), "%s.tmp", fn) >=
			    (int) sizeof(tmp))
				throw NSError("article file name too long",
					      ERROR_LOCATION);
			int e = 0;
			// (0644 as the group's .db; the umask still applies)
			int fd = ::open(tmp, O_WRONLY | O_CREAT | O_TRUNC, 0644);
			if (fd < 0) {
				e = errno;
			} else {
				const char *p = art->c_str();
				size_t left = art->length();
				while (left > 0) {
					ssize_t n = ::write(fd, p, left);
					if (n < 0) {
						if (errno == EINTR)
							continue;
						e = errno;
						break;
					}
					p += n;
					left -= n;
				}
				if (!e && fsync(fd) != 0)
					e = errno;
				if (::close(fd) != 0 && !e && errno != EINTR)
					e = errno;
			}
			if (!e && rename(tmp, fn) != 0)
				e = errno;
			// the new name on the disk too (fsync of the directory),
			// before the record says bigarticle. Where a directory
			// can't be synced (EINVAL, EBADF for a read-only
			// descriptor, ENOTSUP), there is no other way. When
			// this fails, the whole new file has already replaced
			// the old one; only the record stays as it was.
			if (!e) {
				int dfd = ::open(_SpoolDirectory, O_RDONLY);
				if (dfd < 0)
					e = errno;
				else if (fsync(dfd) != 0 && errno != EINVAL &&
					 errno != EBADF
#ifdef ENOTSUP
					 && errno != ENOTSUP
#endif
#ifdef EOPNOTSUPP
					 && errno != EOPNOTSUPP
#endif
					 )
					e = errno;
				if (dfd >= 0)
					::close(dfd);
			}
			if (e) {
				unlink(tmp);
				throw SystemError(string("cannot write ") + fn,
						  e, ERROR_LOCATION);
			}
			*data = bigarticle;
		} else {
			VERB(slog.
			     p(Logger::
			       Debug) <<
			     "NVNewsgroup::setarticle: Tried to store an existing article\n");
		}
		if (History::enabled()) {
			try {
				History::add(art->getfield("Message-ID:").c_str(),
					     name(), nbr);
			}
			catch(...) {
			}
		}
	}			/* if(f<=nbr<=l) */
	guard.release();
	ASSERT2(testdb());
}

// True if the caller's group lock stayed held throughout the read,
// including when the slot was absent. False if dropbad upgraded it.
bool NVNewsgroup::stored_over(artnum_t nbr, string &over)
{
	char *data;
	size_t szdata;

	over.clear();
	if (nbr < arrfst || nbr > arrlst)
		return true;
	NVArray::sget(nbr, &data, &szdata);
	if (!data)
		return true;
	if (*data == article) {
		Article art(nbr, data + 1, szdata - 2);
		try {
			_OverviewFormat->convert(art, over);
		}
		catch(const InvalidArticleError &) {
			over.clear();
			dropbad(nbr, string(data, szdata));
			return false;
		}
	} else {
		// sget validated the record type: bigarticle or overview.
		over = data + 1;
		scrub_over(over);
	}
	return true;
}

const char *NVNewsgroup::getover(artnum_t nbr)
{
	static string over;
	NVLock guard(*this, NVcontainer::ShrdLock);
	stored_over(nbr, over);
	guard.release();
	return over.c_str();
}

bool NVNewsgroup::history_over(const char *id, artnum_t nbr, string &over)
{
	NVLock guard(*this, NVcontainer::ShrdLock);
	require_named();
	bool verified = stored_over(nbr, over);
	bool found = verified && !over.empty() &&
	    _OverviewFormat->getfield(over.c_str(), "Message-ID:", 0) == id;
	// A writer can restore this exact location. Hold the group lock
	// through the shard update, in the same order as the writer.
	if (verified && !found)
		History::remove(id, name(), nbr);
	guard.release();
	return found;
}

void NVNewsgroup::setover(const string & over)
{
	//  VERB(slog.p(Logger::Notice) << "NVNewsgroup::setover(over)\n"); 

	unsigned long f, l;
	artnum_t nbr;

	nbr = leading_artnum(over.c_str());
	NVLock guard(*this, NVcontainer::ExclLock);	// (nvalloc may throw)
	NVArray::getsize(&f, &l);
	if (f <= nbr && nbr <= l) {
		char *data;
		size_t szdata;
		unsigned long i;

		i = nbr - arrfst;
		NVArray::sget(nbr, &data, &szdata);
		if (!data) {
			szdata = over.length() + 1 + sizeof(char);
			nvoff_t x =
			    nvalloc(szdata + sizeof(unsigned long));
			data = mem_p + x;
			*((unsigned long *) (data)) = szdata;
			data += sizeof(unsigned long);
			memcpy(data + sizeof(char), over.c_str(),
			       over.length() + 1);
			*data = overview;
			NV_STORE_BARRIER();	// (whole, then indexed)
			arrtab[i] = x;
			if (History::enabled()) {
				std::string id =
				    _OverviewFormat->getfield(over.c_str(),
							      "Message-ID:", 0);
				if (!id.empty())
					History::add(id.c_str(), name(), nbr);
			}
		}
	}
	guard.release();
	ASSERT2(testdb());
}

artnum_t NVNewsgroup::readoverdb(istream & is, ReplyBudget &budget,
				 artnum_t first, artnum_t last)
{
	VERB(slog.p(Logger::Debug) << "NVNewsgroup::readoverdb(&is)\n");

	string line1, line2;
	time_t now;
	artnum_t n, high = 0;
	bool done = false;

	NVLock guard(*this, NVcontainer::ExclLock);
	HistoryBatch hb;	// commit before releasing the group's lock
	require_named();	// a store failure invalidates the upstream reply
	for (;;) {
		size_t wire_bytes = 0;
		nlreadline(is, line1, 0, NNTP_MAXLINE, &wire_bytes);
		if (budget.expired())
			throw ReplyLimitError(budget);
		if (!is.good()) {
			sockstream *socket = dynamic_cast<sockstream *>(&is);
			if (socket && socket->reply_expired())
				throw ReplyLimitError(budget, true);
			break;
		}
		if (line1 == ".") {
			if (!budget.finish(wire_bytes))
				throw ReplyLimitError(budget);
			done = true;
			break;
		}
		if (!budget.add(wire_bytes))
			throw ReplyLimitError(budget);
		n = leading_artnum(line1.c_str());
		if (!n || n < first || n > last)
			continue;
		if (n > high)
			high = n;
		scrub_over(line1);
		if (_OverviewFormat->dotrans) {
			// Convert Record
			_OverviewFormat->convert(line1, line2);
		} else {
			line2 = line1;
		}
		if (_RecordFilter)
			_RecordFilter->filter(line2);
		setover(line2);
	}

	// (a reply cut off isn't complete: overviewrange throws for it)
	if (done) {
		time(&now);
		setmtime(now);
	}
	return high;
}

/*
 * How much is formatted while the group's lock is held, before the records go
 * to the client with the lock released: a client that stops reading must not
 * keep the lock (see printoverdb).
 */
#define PRINT_CHUNK_RECORDS 64
#define PRINT_CHUNK_BYTES 65536
// LISTGROUP prints numbers only, so more of them fit in one lock hold: a
// dense range is bounded by the bytes, a sparse one by the iterations.
#define PRINT_LISTGROUP_STEP 4096

/*
 * Writes a chunk to the client and empties the buffer for the next one,
 * keeping the memory of both: a new buffer (and a copy of it) for every
 * chunk of a long reply made the memory grow with the reply under
 * AddressSanitizer, which keeps freed memory back for a while. The chunk
 * goes out with one write (os << rdbuf() copies character by character
 * with libc++).
 */
static void flush_chunk(ostream & os, stringstream & buf, string & out)
{
	streamsize n = buf.tellp();
	if (n > 0) {
		out.resize((size_t) n);
		buf.rdbuf()->sgetn(&out[0], n);
		os.write(out.data(), n);
	}
	buf.str(string());
	buf.clear();
}

artnum_t NVNewsgroup::printoverdb_stored(ostream & os, artnum_t f,
					 artnum_t l, artnum_t * gap_last)
{
	VERB(slog.p(Logger::Debug) << "NVNewsgroup::printoverdb(os,"
	     << f << "," << l << ")\n");
	// The records go into a buffer under a shortened lock and are written
	// with the lock free: a client that stops reading used to hold the
	// group's shared lock until its send timed out (ClientTimeout), and
	// every session that needed the exclusive lock waited that long.
	// The record is copied under the lock because a record can be freed
	// or the database remapped by another process.
	// (read back by flush_chunk: in and out)
	stringstream buf;
	string out;

	for (;;) {
		artnum_t e, i, last = 0;

		// (a guard: bad_alloc from the buffer kept the shared lock
		// until the session ended, and every writer of the group
		// waited)
		NVLock guard(*this, NVcontainer::ShrdLock);
		if (f < arrfst) {
			if (gap_last && f <= l) {
				*gap_last = arrfst - 1 < l ? arrfst - 1 : l;
				return f;
			}
			f = arrfst;
		}
		e = arrlst < l ? arrlst : l;
		if (f > e) {
			// the index ends below l now: a gap too
			if (gap_last && f <= l) {
				*gap_last = l;
				return f;
			}
			break;
		}
		for (i = f; i <= l && i <= e; i++) {
			sprintover(buf, i);
			last = i;
			if (i == e || (i - f + 1) >= PRINT_CHUNK_RECORDS
			    || buf.tellp() >= PRINT_CHUNK_BYTES)
				break;
		}
		guard.release();
		flush_chunk(os, buf, out);
		if (!os.good() || last >= l)
			break;
		f = last + 1;
	}
	return 0;
}

artnum_t NVNewsgroup::printheaderdb_stored(ostream & os,
					   const char *header,
					   artnum_t f, artnum_t l,
					   const char *pat,
					   artnum_t * gap_last)
{
	char *data;
	string fld, xheader = headerfield(header);
	size_t szdata;
	unsigned long gf, i, gl;

	// As in printoverdb: a bounded chunk under the lock, the write with
	// the lock free, so a client that stops reading does not keep it.
	// (read back by flush_chunk: in and out)
	stringstream buf;
	string out;

	for (;;) {
		unsigned long e, last = 0;

		NVLock guard(*this, NVcontainer::ShrdLock);	// (as above)
		NVArray::getsize(&gf, &gl);
		if (f < gf) {
			if (gap_last && f <= l) {
				*gap_last = gf - 1 < l ? gf - 1 : l;
				return f;
			}
			f = gf;
		}
		e = l > gl ? gl : (unsigned long) l;
		if (f > e) {
			if (gap_last && f <= l) {	// (as above)
				*gap_last = l;
				return f;
			}
			break;
		}
		for (i = (unsigned long) f; i <= e; i++) {
			NVArray::sget(i, &data, &szdata);
			if (data && (*data == article || *data == bigarticle
				     || *data == overview)) {
				bool found = true, bad = false;
				if (*data == article) {
					//FIX! This is inefficient!
					//FIX! The article is copied and all the overview data is copied 
					//FIX! again. We should allow Articles to use externally provided 
					//FIX! memory (eg. memory from the NVNewsgroup).
					// szdata ... Size of article including the trailing \0 plus
					//            1char (= InformationTag of NVNewsgroup)
					Article art(i, data + sizeof(char),
						    szdata - sizeof(char) - 1);
					try {
						// Lines is the count of body lines
						// (:lines), as in the overview, not
						// the poster's Lines header
						if (strcasecmp(xheader.c_str(),
							       "lines:") == 0) {
							char n[32];
							snprintf(n, sizeof(n), "%lu",
								 art.bodylines());
							fld = n;
						} else
							fld = art.getfield(xheader.c_str(), 0);
					} catch(NoSuchFieldError & nfe) {
						found = false;
					} catch(const InvalidArticleError & e) {
						bad = true;
					}
				} else {
					const char *over = data + sizeof(char);
					try {
						fld =
						    _OverviewFormat->getfield(over,
									      xheader.c_str(),
									      0);
					} catch(NoSuchFieldError & nfe) {
						found = false;
					}
				}
				if (bad)
					dropbad(i, string(data, szdata));
				else
					headerline(buf, i, found ? &fld : NULL, pat);
			}
			last = i;
			if (i == e || (i - f) + 1 >= PRINT_CHUNK_RECORDS
			    || buf.tellp() >= PRINT_CHUNK_BYTES)
				break;
		}
		guard.release();
		flush_chunk(os, buf, out);
		if (!os.good() || last >= l)
			break;
		f = last + 1;
	}
	return 0;
}

artnum_t NVNewsgroup::printlistgroup_stored(ostream & os, artnum_t f,
					    artnum_t l, artnum_t * gap_last)
{
	VERB(slog.
	     p(Logger::Debug) << "NVNewsgroup::printlistgroup(&os," << f
	     << "," << l << ")\n");

	// As in printoverdb: a bounded chunk under the lock, the write with
	// the lock free.
	// (read back by flush_chunk: in and out)
	stringstream buf;
	string out;

	for (;;) {
		artnum_t e, i;

		NVLock guard(*this, NVcontainer::ShrdLock);	// (as above)
		if (f < arrfst) {
			if (gap_last && f <= l) {
				*gap_last = arrfst - 1 < l ? arrfst - 1 : l;
				return f;
			}
			f = arrfst;
		}
		e = l < arrlst ? l : arrlst;
		if (f > e) {
			if (gap_last && f <= l) {	// (as above)
				*gap_last = l;
				return f;
			}
			break;
		}
		for (i = f; i <= e; i++) {
			if (shas_element(i))
				buf << i << "\r\n";
			if (i == e || (i - f) + 1 >= PRINT_LISTGROUP_STEP
			    || buf.tellp() >= PRINT_CHUNK_BYTES)
				break;
		}
		guard.release();
		flush_chunk(os, buf, out);
		if (!os.good() || i >= l)
			break;
		f = i + 1;
	}
	return 0;
}

/*
 * Local Variables:
 * mode: c++
 * tab-width: 4
 * c-basic-offset: 4
 * End:
 */
