#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <time.h>
#include <unistd.h>

#include <algorithm>
#include <exception>
#include <string>
#include <vector>

#include "Error.h"
#include "Logger.h"
#include "CrashOrder.h"
#include "NVHash.h"
#include "History.h"
#include "md5.h"
#include "util.h"

using namespace std;

/*
 * Record layout in a shard (the data of an NVHash record):
 *   16 bytes   md5(message-id)
 *   n+1 bytes  message-id, NUL
 *   m+1 bytes  locations "group:number,...", NUL
 * Bucket 0 of every shard also holds the format record: 16 zero bytes,
 * an empty message-id, and HISTORY_MAGIC.
 */
#define HISTORY_MAGIC "NewsCache history 2: md5 routing 16x65536"

namespace {

struct Corrupt {
};

// The shard's file is no longer the one under its name (see prune).
struct Moved {
};

// prune visited more records in one walk of a shard than its file has
// room for (see Shard::collect).
struct Budget {
};

// A history record copied out of a shard for prune.
struct PruneRec {
	string msgid, locs;
};

class Shard:public NVHash {
  public:
	string path;
	pid_t pid;		// process that opened it (0: not open)
	bool usable;
	time_t retry_at;	// not usable: no new attempt to open before

	Shard():NVHash(), pid(0), usable(false), retry_at(0) {
	}

	// Moves the file aside the way NVcontainer does for any damaged
	// database: under a lock on the directory, and only if it is still
	// the file this process has open (another process may have moved it
	// already and started a new one, which must stay).
	void move_aside(const char *why) {
		corrupt(string("history shard ") + why);
	}

	using NVHash::lock;
	using NVHash::Record;
	using NVHash::is_named_file;

	void check(nvoff_t o) {
		if (o < 16 || o % sizeof(unsigned long) != 0 ||
		    o + sizeof(Record) > mem_sz)
			throw Corrupt();
		Record *r = o2r(o);
		if (r->szdata > mem_sz - o - sizeof(Record))
			throw Corrupt();
	}

	// The record of (digest, msgid) in bucket b and its predecessor,
	// or NULL. Needs a lock.
	Record *sfind(int b, const unsigned char *dg, const char *msgid,
		      Record ** pprev) {
		if (!hashtab || hashsz != History::BUCKETS)
			throw Corrupt();
		nvoff_t t = hashtab[b];
		if (!t)
			return NULL;
		check(t);
		Record *tail = o2r(t), *prev = tail, *r;
		size_t n = 0, max = mem_sz / sizeof(Record);
		size_t idlen = strlen(msgid);
		do {
			check(prev->next);
			r = o2r(prev->next);
			if (r->szdata >= 16 + idlen + 2 &&
			    memcmp(r->datap(), dg, 16) == 0 &&
			    memcmp(r->datap() + 16, msgid, idlen + 1) == 0) {
				if (pprev)
					*pprev = prev;
				return r;
			}
			prev = r;
			if (++n > max)
				throw Corrupt();
		} while (r != tail);
		return NULL;
	}

	// Copies the records (not the format record) of whole buckets, from
	// bucket b on, into out until at least limit records were visited,
	// and returns the first bucket not copied (BUCKETS at the end).
	// Checks the links like sfind. Needs a lock.
	//
	// Damage (Corrupt): a chain that loops without coming back to its
	// tail, or longer than the file has room for, or a record reached
	// twice within the slice. Under one lock nothing changes, and a sound
	// record is in one chain only, so a record reached twice means links
	// that alias (buckets pointing into another bucket's chain).
	//
	// visited adds up the records visited in all slices of one walk; more
	// than the file has room for (taken anew at each lock) throws Budget.
	// That is no proof of damage: between slices, records of buckets
	// already read may be removed and their space used again by new
	// records in buckets still ahead, so a sound shard under heavy change
	// gets there too. It bounds what aliasing that spans slices costs
	// (each slice reaching the same chain once, which no slice can see)
	// to about one walk of a full file; prune then checks the shard with
	// verify().
	int collect(int b, size_t limit, vector < PruneRec > &out,
		    size_t & visited) {
		if (!hashtab || hashsz != History::BUCKETS)
			throw Corrupt();
		size_t max = mem_sz / sizeof(Record);
		vector < nvoff_t > seen;
		for (; b < History::BUCKETS && seen.size() < limit; b++) {
			nvoff_t t = hashtab[b];
			if (!t)
				continue;
			check(t);
			Record *tail = o2r(t), *prev = tail, *r;
			// a loop that misses the tail, found as in Brent's method
			Record *mark = tail;
			size_t n = 0, lap = 0, power = 1;
			do {
				check(prev->next);
				r = o2r(prev->next);
				if (r != tail && r == mark)
					throw Corrupt();
				seen.push_back(prev->next);
				if (r->szdata >= 18) {
					const char *id = r->datap() + 16,
					    *e = r->datap() + r->szdata;
					size_t idl = strnlen(id, e - id);
					if (idl > 0 && id + idl < e) {
						out.push_back(PruneRec());
						out.back().msgid.assign(id, idl);
						out.back().locs = locations(r);
					}
				}
				prev = r;
				if (++n > max)
					throw Corrupt();
				if (++lap == power) {
					mark = r;
					power *= 2;
					lap = 0;
				}
			} while (r != tail);
			visited += n;
			if (visited > max) {
				check_unique(seen);
				throw Budget();
			}
		}
		check_unique(seen);
		return b;
	}

	// Walks the whole shard, counting the records visited, as prune
	// did before it read in slices: under one lock nothing changes, so
	// more than the file has room for is damage (Corrupt), also links
	// that alias across what would be slices. Needs a lock.
	void verify(void) {
		if (!hashtab || hashsz != History::BUCKETS)
			throw Corrupt();
		size_t max = mem_sz / sizeof(Record), n = 0;
		for (int b = 0; b < History::BUCKETS; b++) {
			nvoff_t t = hashtab[b];
			if (!t)
				continue;
			check(t);
			Record *tail = o2r(t), *prev = tail, *r;
			do {
				check(prev->next);
				r = o2r(prev->next);
				prev = r;
				if (++n > max)
					throw Corrupt();
			} while (r != tail);
		}
	}

	// Corrupt if an offset is in v twice.
	static void check_unique(vector < nvoff_t > &v) {
		sort(v.begin(), v.end());
		if (adjacent_find(v.begin(), v.end()) != v.end())
			throw Corrupt();
	}

	// The locations string of a record ("" if it has none).
	string locations(Record * r) {
		const char *p = r->datap() + 16, *e = r->datap() + r->szdata;
		p += strnlen(p, e - p) + 1;
		if (p >= e)
			return "";
		return string(p, strnlen(p, e - p));
	}

	void sunlink(int b, Record * r, Record * prev) {
		if (r == prev) {
			hashtab[b] = 0;
		} else {
			// The bucket's entry first: a process killed between
			// the two stores leaves r as the first record of a
			// whole chain (the next update removes it), not an
			// entry that points outside its chain, which made the
			// next lookup discard the shard.
			if (o2r(hashtab[b]) == r)
				hashtab[b] = r2o(prev);
			NV_STORE_BARRIER();
			NV_TEST_KILL_POINT("history-unlink");
			prev->next = r->next;
		}
		nvfree(r2o(r));
	}

	void sput(int b, const unsigned char *dg, const char *msgid,
		  const string & locs) {
		string data((const char *) dg, 16);
		data += msgid;
		data += '\0';
		data += locs;
		data += '\0';
		sadd(b, data.data(), data.size());
	}

	bool open_checked(bool existing_only) {
		static const unsigned char zero[16] = { 0 };
		try {
			NVHash::open(path.c_str(), History::BUCKETS,
				     existing_only ? ExistingOnly : 0);
		}
		catch(const SystemError &e) {
			if (existing_only && e._errno == ENOENT)
				return false;
			throw;
		}
		lock(ExclLock);
		try {
			if (gethashsz() != History::BUCKETS)
				throw Corrupt();
			Record *m = sfind(0, zero, "", NULL);
			if (!m) {
				if (!sis_empty())
					throw Corrupt();
				sput(0, zero, "", HISTORY_MAGIC);
			} else if (locations(m) != HISTORY_MAGIC) {
				throw Corrupt();
			}
		}
		catch(...) {
			lock(UnLock);
			throw;
		}
		lock(UnLock);
		return true;
	}
};

// How long a shard that could not be opened stays unused.
const int RETRY_SECONDS = 5;

string spool;			// "" = disabled
Shard shards[History::SHARDS];

struct Op {
	bool add;
	bool only_if_missing;
	string msgid, group;
	artnum_t nbr;
};
int batch_depth = 0;
vector < Op > batch;

/*
 * After damage History found itself (Corrupt): moves the shard aside and
 * starts it empty (see move_aside: a shard another process has replaced
 * already is left alone). After an Error from the container (it has
 * handled a damaged file itself, or can't open one), it only closes the
 * shard: moving it aside again would move the new, sound file. Either
 * way the next use opens the file anew and checks its format record.
 */
void reset_shard(Shard & s, const char *why, bool damaged)
{
	if (damaged) {
		try {
			s.move_aside(why);
		}
		catch(...) {
		}
	} else {
		// (logging can fail when memory has run out; this is the
		// recovery, it must not throw)
		try {
			slog.p(Logger::Notice) << "history: " << s.path << " "
			    << why << ", reopening\n";
		}
		catch(...) {
		}
	}
	try {
		s.close();
	}
	catch(...) {
	}
	s.pid = 0;
	s.usable = false;
}

// The shard, open in this process, or NULL if it can't be used.
Shard *shard(int n, bool existing_only = false)
{
	Shard & s = shards[n];
	if (spool.empty())
		return NULL;
	if (s.pid == getpid() && s.usable) {
		// newscacheclean removes the files when the history takes too
		// much space, and a damaged one is moved aside: this process
		// went on in the file without a name, where no other session
		// saw what it added.
		if (s.is_named_file())
			return &s;
		reset_shard(s, "was removed or replaced", false);
	}
	if (s.pid == getpid()) {
		// The last attempts to open it failed (EMFILE, ENOSPC, ...
		// may have been short-lived): try again later, but not at
		// every call, which would cost an open() each time for a
		// shard that stays broken.
		if (time(NULL) < s.retry_at)
			return NULL;
	}
	// first use in this process (or after a fork)
	if (s.pid != 0) {
		try {
			s.close();
		}
		catch(...) {
		}
	}
	s.pid = getpid();
	s.usable = false;
	char name[8];
	snprintf(name, sizeof(name), "%x", n);
	s.path = spool + "/.history/" + name;
	for (int attempt = 0; attempt < 2; attempt++) {
		try {
			if (!s.open_checked(existing_only)) {
				s.pid = 0;
				return NULL;
			}
			s.usable = true;
			return &s;
		}
		catch(Corrupt &) {
			reset_shard(s, "is damaged or of another format", true);
		}
		catch(Error & e) {
			// make_current renames a damaged file to .bad itself
			slog.p(Logger::Error) << "history: cannot open "
			    << s.path << ": " << e._errtext << "\n";
			try {
				s.close();
			}
			catch(...) {
			}
		}
		catch(...) {
			slog.p(Logger::Error) << "history: cannot open "
			    << s.path << "\n";
			try {
				s.close();
			}
			catch(...) {
			}
		}
		s.pid = getpid();
	}
	s.retry_at = time(NULL) + RETRY_SECONDS;
	return NULL;
}

void md5digest(const char *msgid, unsigned char dg[16])
{
	MD5_CTX ctx;
	MD5Init(&ctx);
	MD5Update(&ctx, (const unsigned char *) msgid, strlen(msgid));
	MD5Final(dg, &ctx);
}

// "group:number" tokens of a locations string.
vector < History::Location > parse(const string & locs)
{
	vector < History::Location > v;
	string::size_type i = 0;
	while (i < locs.size()) {
		string::size_type e = locs.find(',', i);
		if (e == string::npos)
			e = locs.size();
		string tok = locs.substr(i, e - i);
		string::size_type c = tok.rfind(':');
		artnum_t n;
		if (c != string::npos && c > 0 &&
		    parse_artnum(tok.c_str() + c + 1, &n)) {
			History::Location l;
			l.group = tok.substr(0, c);
			l.nbr = n;
			v.push_back(l);
		}
		i = e + 1;
	}
	return v;
}

string unparse(const vector < History::Location > &v)
{
	string s;
	char buf[32];
	for (size_t i = 0; i < v.size(); i++) {
		if (i)
			s += ',';
		snprintf(buf, sizeof(buf), "%llu",
			 (unsigned long long) v[i].nbr);
		s += v[i].group + ':' + buf;
	}
	return s;
}

bool valid_group(const char *g)
{
	return *g && !strpbrk(g, ":,\r\n\t ") && strlen(g) < 512;
}

// Applies one add or remove to shard s (which must be locked).
void apply(Shard & s, int b, const unsigned char *dg, const Op & op)
{
	Shard::Record *prev, *r = s.sfind(b, dg, op.msgid.c_str(), &prev);
	vector < History::Location > v;
	if (r)
		v = parse(s.locations(r));
	vector < History::Location > old = v;
	size_t i;
	for (i = 0; i < v.size() && v[i].group != op.group; i++);
	if (op.add) {
		if (i < v.size()) {
			if (op.only_if_missing || v[i].nbr == op.nbr)
				return;
			v[i].nbr = op.nbr;
		} else {
			History::Location l;
			l.group = op.group;
			l.nbr = op.nbr;
			v.push_back(l);
		}
	} else {
		if (i == v.size() || v[i].nbr != op.nbr)
			return;
		v.erase(v.begin() + i);
	}
	if (r)
		s.sunlink(b, r, prev);
	if (!v.empty())
		s.sput(b, dg, op.msgid.c_str(), unparse(v));
}

// Applies ops (all for shard n) under one lock.
void apply_all(int n, const vector < const Op *>&ops)
{
	Shard *s = shard(n);
	if (!s)
		return;
	try {
		s->lock(NVcontainer::ExclLock);
		try {
			for (size_t i = 0; i < ops.size(); i++) {
				unsigned char dg[16];
				int sh, b;
				History::route(ops[i]->msgid.c_str(), dg, &sh, &b);
				apply(*s, b, dg, *ops[i]);
			}
		}
		catch(...) {
			s->lock(NVcontainer::UnLock);
			throw;
		}
		s->lock(NVcontainer::UnLock);
	}
	catch(Corrupt &) {
		reset_shard(*s, "is damaged", true);
	}
	catch(Error & e) {
		slog.p(Logger::Error) << "history: " << s->path << ": "
		    << e._errtext << "\n";
		reset_shard(*s, "failed", false);
	}
}

void flush(void);

void queue_op(bool add, const char *msgid, const char *group, artnum_t nbr,
	      bool only_if_missing = false)
{
	if (spool.empty() || !msgid || !group || !valid_msgid(msgid) ||
	    !valid_group(group))
		return;
	Op op;
	op.add = add;
	op.only_if_missing = only_if_missing;
	op.msgid = msgid;
	op.group = group;
	op.nbr = nbr;
	batch.push_back(op);
	if (batch_depth == 0 || batch.size() >= History::FLUSH_OPS)
		flush();
}

struct PruneCtx {
	bool (*keep) (const string & group, void *arg);
	void *arg;
	vector < Op > ops;
};

void prune_one(const string & msgid, const string & locs, void *a)
{
	PruneCtx *ctx = (PruneCtx *) a;
	vector < History::Location > v = parse(locs);
	for (size_t i = 0; i < v.size(); i++) {
		if (!ctx->keep(v[i].group, ctx->arg)) {
			Op op;
			op.add = false;
			op.only_if_missing = false;
			op.msgid = msgid;
			op.group = v[i].group;
			op.nbr = v[i].nbr;
			ctx->ops.push_back(op);
		}
	}
}

}				// namespace

void History::route(const char *msgid, unsigned char dg[16], int *shard,
		    int *bucket)
{
	md5digest(msgid, dg);
	// hex digit 0 -> shard, hex digits 1 and 2 -> bucket
	*shard = dg[0] >> 4;
	// hex digits 1 to 4 -> bucket
	*bucket = ((dg[0] & 0xf) << 12) | (dg[1] << 4) | (dg[2] >> 4);
}

void History::setspooldir(const char *spooldir)
{
	if (!spool.empty() || !spooldir || !*spooldir)
		return;
	string dir = string(spooldir) + "/.history";
	if (mkdir(dir.c_str(), 0755) != 0 && errno != EEXIST) {
		slog.p(Logger::Error) << "history: cannot create " << dir
		    << ": " << strerror(errno) << "\n";
		return;
	}
	spool = spooldir;
}

bool History::enabled(void)
{
	return !spool.empty();
}

void History::add(const char *msgid, const char *group, artnum_t nbr)
{
	queue_op(true, msgid, group, nbr);
}

bool History::has_location(const char *msgid, const char *group)
{
	if (!group || !valid_group(group))
		return false;
	vector < Location > v;
	lookup(msgid, v);
	for (size_t i = 0; i < v.size(); i++)
		if (v[i].group == group)
			return true;
	return false;
}

void History::note(const char *msgid, const char *group, artnum_t nbr)
{
	// An existing group location makes this a no-op: nothing is written,
	// so it needs no ordering against a later removal. In a batch,
	// earlier queued operations are not visible yet, so skip this check.
	// (getarticle asks has_location first without the group lock and calls
	// note only under the shared group lock, for a still named database.)
	if (batch_depth == 0 && has_location(msgid, group))
		return;
	// If it was absent, check again while adding under the shard's
	// exclusive lock, so another writer's location is not replaced.
	queue_op(true, msgid, group, nbr, true);
}

void History::remove(const char *msgid, const char *group, artnum_t nbr)
{
	queue_op(false, msgid, group, nbr);
}

// (logging can fail too when memory has run out)
static void log_dropped(const char *why)
{
	try {
		slog.p(Logger::Error) << "history: updates dropped: " << why
		    << "\n";
	}
	catch(...) {
	}
}

void History::begin(void)
{
	batch_depth++;
}

void History::commit(void)
{
	if (batch_depth > 0 && --batch_depth > 0)
		return;
	// Never throws: HistoryBatch's destructor calls it, also while an
	// exception unwinds the stack, and an exception leaving a destructor
	// ends the process (std::terminate, SIGABRT). Corrupt and Error are
	// handled per shard in apply_all; what is left here (std::bad_alloc
	// when memory runs out) drops the rest of the batch. The history is
	// an index: a lost update costs a lookup, not an article.
	try {
		flush();
	}
	catch(const std::exception & e) {
		batch.clear();
		log_dropped(e.what());
	}
	catch(...) {
		batch.clear();
		log_dropped("unknown exception");
	}
}

namespace {

// Applies the queued adds and removes, with one lock per shard.
void flush(void)
{
	if (batch.empty())
		return;
	vector < Op > ops;
	ops.swap(batch);
	vector < const Op *>per[History::SHARDS];
	for (size_t i = 0; i < ops.size(); i++) {
		unsigned char dg[16];
		int sh, b;
		History::route(ops[i].msgid.c_str(), dg, &sh, &b);
		per[sh].push_back(&ops[i]);
	}
	for (int n = 0; n < History::SHARDS; n++) {
		if (!per[n].empty())
			apply_all(n, per[n]);
	}
}

}				// namespace

int History::lookup(const char *msgid, vector < Location > &locs)
{
	locs.clear();
	if (spool.empty() || !valid_msgid(msgid))
		return 0;
	unsigned char dg[16];
	int sh, b;
	route(msgid, dg, &sh, &b);
	Shard *s = shard(sh);
	if (!s)
		return 0;
	try {
		s->lock(NVcontainer::ShrdLock);
		try {
			Shard::Record *r = s->sfind(b, dg, msgid, NULL);
			if (r)
				locs = parse(s->locations(r));
		}
		catch(...) {
			s->lock(NVcontainer::UnLock);
			throw;
		}
		s->lock(NVcontainer::UnLock);
	}
	catch(Corrupt &) {
		reset_shard(*s, "is damaged", true);
		locs.clear();
	}
	catch(Error & e) {
		slog.p(Logger::Error) << "history: " << s->path << ": "
		    << e._errtext << "\n";
		reset_shard(*s, "failed", false);
		locs.clear();
	}
	return locs.size();
}

long History::prune(bool (*keep) (const string & group, void *arg),
		    void *arg)
{
	long dropped = 0;
	if (spool.empty())
		return 0;
	for (int n = 0; n < SHARDS; n++) {
		Shard *s;
		try {
			// Pruning happens after the cleaner accounts for the spool.
			// Only a writer needs to allocate a missing shard here.
			s = shard(n, true);
		}
		catch(...) {
			// (std::bad_alloc: a path, or a log line of its own
			// recovery) this shard is left, the others still pruned
			s = NULL;
		}
		if (!s)
			continue;
		/*
		 * A slice of whole buckets at a time: a session that stores
		 * into this shard (holding its group's lock meanwhile) waits
		 * for one slice, not for the walk of the whole shard. Between
		 * the slices the shard may change and be mapped anew, so only
		 * copies are kept across locks. A record stays in its bucket
		 * when it changes, so each one is read once, as it is when its
		 * bucket is read. Unlocking gives a waiting writer a chance to
		 * take the shard, not a guarantee (file locks keep no queue);
		 * the check of a slice without the lock leaves it the time.
		 *
		 * Another process that finds the file damaged moves it aside
		 * without the file's lock, also between two slices: this one
		 * would go on in the file moved aside. So each lock first
		 * checks that the file is still the one under its name, and
		 * the shard is left for this run if not.
		 */
		bool ok = true, over = false;
		size_t visited = 0;
		for (int b = 0; ok && !over && b < BUCKETS;) {
			vector < PruneRec > recs;
			try {
				s->lock(NVcontainer::ShrdLock);
				try {
					if (!s->is_named_file())
						throw Moved();
					b = s->collect(b, PRUNE_SLICE, recs, visited);
				}
				catch(...) {
					s->lock(NVcontainer::UnLock);
					throw;
				}
				s->lock(NVcontainer::UnLock);
			}
			catch(Corrupt &) {
				reset_shard(*s, "is damaged", true);
				break;
			}
			catch(Moved &) {
				reset_shard(*s, "was moved aside", false);
				break;
			}
			catch(Budget &) {
				over = true;	// checked below, after the walk
				break;
			}
			catch(...) {
				reset_shard(*s, "failed", false);
				break;
			}
			// Parsed and checked without the lock (keep may stat).
			// What fails here (std::bad_alloc) ends this shard's
			// walk, as when the walk itself fails.
			PruneCtx ctx;
			ctx.keep = keep;
			ctx.arg = arg;
			try {
				for (size_t i = 0; i < recs.size(); i++)
					prune_one(recs[i].msgid, recs[i].locs,
						  &ctx);
			}
			catch(...) {
				reset_shard(*s, "failed", false);
				break;
			}
			vector < Op > &ops = ctx.ops;
			if (ops.empty())
				continue;
#ifdef NEWSCACHE_TEST_HISTORY_PRUNE_RACE
			// Test-only barrier after the shared-lock snapshot, before applying.
			{
				const char *ready = getenv("NEWSCACHE_TEST_PRUNE_READY_FD");
				const char *go = getenv("NEWSCACHE_TEST_PRUNE_GO_FD");
				if (ready && go) {
					char byte = 'x';
					if (write(atoi(ready), &byte, 1) != 1 ||
					    read(atoi(go), &byte, 1) != 1)
						_exit(99);
					unsetenv("NEWSCACHE_TEST_PRUNE_READY_FD");
					unsetenv("NEWSCACHE_TEST_PRUNE_GO_FD");
				}
			}
#endif
			// A group or its location may have been recreated after
			// collection. Recheck both while holding the shard
			// exclusively: a concurrent history writer then either
			// happened before this check or will add its location
			// after the removal.
			try {
				s->lock(NVcontainer::ExclLock);
				try {
					if (!s->is_named_file())
						throw Moved();
					for (size_t i = 0; i < ops.size(); i++) {
						const Op &op = ops[i];
						unsigned char dg[16];
						int sh, rb;
						route(op.msgid.c_str(), dg, &sh, &rb);
						Shard::Record *r =
						    s->sfind(rb, dg, op.msgid.c_str(), NULL);
						if (!r)
							continue;
						vector < Location > v = parse(s->locations(r));
						bool same = false;
						for (size_t j = 0; j < v.size(); j++)
							if (v[j].group == op.group &&
							    v[j].nbr == op.nbr) {
								same = true;
								break;
							}
						if (same && !keep(op.group, arg)) {
							apply(*s, rb, dg, op);
							dropped++;
						}
					}
				}
				catch(...) {
					s->lock(NVcontainer::UnLock);
					throw;
				}
				s->lock(NVcontainer::UnLock);
			}
			catch(Corrupt &) {
				reset_shard(*s, "is damaged", true);
				ok = false;
			}
			catch(Moved &) {
				reset_shard(*s, "was moved aside", false);
				ok = false;
			}
			catch(Error & e) {
				try {
					slog.p(Logger::Error) << "history: " << s->path
					    << ": " << e._errtext << "\n";
				}
				catch(...) {
				}
				reset_shard(*s, "failed", false);
				ok = false;
			}
			catch(...) {
				// (std::bad_alloc in keep, parse or apply) as in
				// the walk
				reset_shard(*s, "failed", false);
				ok = false;
			}
		}
		if (!over)
			continue;
		/*
		 * The walk visited more records than the file has room for:
		 * heavy change between slices, or links that alias across
		 * slices, which no slice sees. One walk of the whole shard
		 * under one shared lock tells them apart, as prune checked
		 * every shard before it read in slices. Only in this rare
		 * case is the shard held for a whole walk (no copies, no
		 * keep: it only counts).
		 */
		try {
			s->lock(NVcontainer::ShrdLock);
			try {
				if (!s->is_named_file())
					throw Moved();
				s->verify();
			}
			catch(...) {
				s->lock(NVcontainer::UnLock);
				throw;
			}
			s->lock(NVcontainer::UnLock);
			try {
				slog.p(Logger::Warning) << "history: " << s->path
				    << " changed too much while it was pruned,"
				    " left for the next run\n";
			}
			catch(...) {
			}
		}
		catch(Corrupt &) {
			reset_shard(*s, "is damaged", true);
		}
		catch(Moved &) {
			reset_shard(*s, "was moved aside", false);
		}
		catch(...) {
			reset_shard(*s, "failed", false);
		}
	}
	return dropped;
}

/*
 * Local Variables:
 * mode: c++
 * tab-width: 4
 * c-basic-offset: 4
 * End:
 */
