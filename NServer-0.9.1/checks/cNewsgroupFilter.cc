#include <iostream>
#include <string>
#include <cstring>

#include "NewsgroupFilter.h"
#include "util.h"
#include "wildmat.h"

using namespace std;

#define V(x) if(verbose) { x; }

NewsgroupFilter filters[] = {
	NewsgroupFilter("at.*"),
	NewsgroupFilter("comp.*"),
	NewsgroupFilter("comp.*,!comp.os.windows.*"),
	NewsgroupFilter("at.*,!at.secret.*,!at.top.secret.*"),
	NewsgroupFilter("at.*,!at.top.secret.*,comp.os.linux.*"),
	NewsgroupFilter("at.*,!at.top.*"),
	NewsgroupFilter("at.*,!at.top.top.top.*"),
	NewsgroupFilter("at.top.top.*,!at.top.top.top.*")
};
int filters_n = sizeof(filters) / sizeof(filters[0]);

const char *newsgroups[] = {
	"at.tuwien.general",
	"comp.os.linux",
	"at.top.secret.aaa",
	"at.top.top.secret.xxx",
	"at.top.top.top.secret.yyy",
	"at.top.top.top.top.secret.zzz",
	"at.secret.bbb",
	"foo.bar"
};
int newsgroups_n = sizeof(newsgroups) / sizeof(newsgroups[0]);

int ef = 0;
int verbose = 0;

#define MAX(X,Y) (((X)>(Y))?(X):(Y))
#define MIN(X,Y) (((X)<(Y))?(X):(Y))

class CheckAND {
      public:
	void operator() (const NewsgroupFilter & f1,
			 const NewsgroupFilter & f2) {
		NewsgroupFilter f1OPf2(f1);
		 f1OPf2 &= f2;

		for (int i = 0; i < newsgroups_n; i++) {
			int f1OPf2m =
			    (f1OPf2.matches(newsgroups[i]) > 0) ? 1 : -1;
			int f1OPf2n = (f1.matches(newsgroups[i]) > 0
				       && f2.matches(newsgroups[i]) >
				       0) ? 1 : -1;

			if (f1OPf2n == f1OPf2m) {
				cout << "+" << flush;
			} else {
				cout << "-" << flush;
				ef++;
				V(cout << endl;
				  cout << "{" << f1 << "} and {" << f2 <<
				  "}=={" << f1OPf2 << "}" << endl;
				  cout << newsgroups[i] << flush;
				    );
			}
		}
		cout << " " << flush;
	}
};

class CheckOR {
      public:
	void operator() (const NewsgroupFilter & f1,
			 const NewsgroupFilter & f2) {
		NewsgroupFilter f1OPf2(f1);
		 f1OPf2 |= f2;

		for (int i = 0; i < newsgroups_n; i++) {
			int f1OPf2m =
			    (f1OPf2.matches(newsgroups[i]) > 0) ? 1 : -1;
			int f1OPf2n = (f1.matches(newsgroups[i]) > 0
				       || f2.matches(newsgroups[i]) >
				       0) ? 1 : -1;

			if (f1OPf2n == f1OPf2m) {
				cout << "+" << flush;
			} else {
				cout << "-" << flush;
				ef++;
				V(cout << endl;
				  cout << "{" << f1 << "} and {" << f2 <<
				  "}=={" << f1OPf2 << "}" << endl;
				  cout << newsgroups[i] << flush;
				    );
			}
		}
		cout << " " << flush;
	}
};

// Fill the stack below the caller with non-NUL bytes, so that a read past
// the end of an empty std::string (whose buffer is on the stack) goes on
// instead of stopping at a stray NUL; ASan then reports it.
__attribute__((noinline)) static void dirty_stack()
{
	volatile char b[4096];
	for (int i = 0; i < (int) sizeof(b); i++)
		b[i] = 'x';
}

// f1 op f2 must give want.
__attribute__((noinline)) static void check_combine(const char *f1, char op,
						    const char *f2,
						    const char *want)
{
	NewsgroupFilter f(f1);
	if (op == '|')
		f |= NewsgroupFilter(f2);
	else
		f &= NewsgroupFilter(f2);
	if (f.getRulelist() == want) {
		cout << "+" << flush;
	} else {
		cout << "-" << flush;
		V(cout << " {" << f1 << "} " << op << "= {" << f2 << "} gave {"
		  << f << "}, want {" << want << "} ");
		ef++;
	}
}

template < class Check > void combine_filters(Check check)
{
	for (int i = 0; i < filters_n; i++) {
		NewsgroupFilter fi(filters[i]);
		cout << i << ": " << flush;
		for (int j = 0; j < filters_n; j++) {
			NewsgroupFilter fj(filters[j]);
			check(fi, fj);
		}
		cout << endl;
	}
}

int main(int argc, char *argv[])
{
	if (argc > 1 && strcmp(argv[1], "-v") == 0)
		verbose = 1;
	cout << "cNewsgroupFilter:\n";

	cout << "operator&=:\n";
	combine_filters(CheckAND());

	cout << "operator|=:\n";
	combine_filters(CheckOR());

	// Rules longer than a newsgroup name (513 bytes) used to overflow
	// the iterator's fixed buffer when filters were combined.
	cout << "long rules: " << flush;
	{
		std::string longrule(5000, 'x'), longgroup(5000, 'x');
		longrule += ".*";
		longgroup += ".y";
		NewsgroupFilter f("at.*"), g(("*,!" + longrule).c_str());
		NewsgroupFilter h(longrule.c_str());
		f |= h;
		g &= NewsgroupFilter("*");
		NewsgroupFilter copy(f);
		copy = f;
		if (f.matches(longgroup.c_str()) > 0
		    && f.matches("at.tuwien.general") > 0
		    && f.matches("foo.bar") <= 0
		    && g.matches(longgroup.c_str()) <= 0) {
			cout << "+" << endl;
		} else {
			cout << "-" << endl;
			ef++;
		}
	}

	// An empty rule (an empty filter, "a,,b", a trailing comma) added to
	// a list that was still empty read past both strings in
	// add_rule_to_rulelist: e.g. "LIST ACTIVE.TIMES ," with List *, or a
	// login whose auth-file line has empty List/Read/PostTo fields.
	cout << "empty rules: " << flush;
	{
		static const struct {
			const char *f1, op, *f2, *want;
		} c[] = {
			{ "", '|', "", "" },
			{ "*", '&', ",", "" },
			{ "a,", '&', ",", "" },
			{ "at.*", '|', "", "at.*" },
			{ "", '|', "at.*,,comp.*,", "at.*,comp.*" },
			{ "at.*,,!at.x.*", '&', "*", "at.*,!at.x.*" },
		};
		for (size_t i = 0; i < sizeof(c) / sizeof(c[0]); i++) {
			dirty_stack();
			check_combine(c[i].f1, c[i].op, c[i].f2, c[i].want);
		}
		cout << endl;
	}

	// Rules that match equally well: the exact name counts, then the one
	// with !. The first one did, so "at.x*,!at.x" let at.x in.
	cout << "equal rules: " << flush;
	{
		static const struct {
			const char *rules;
			bool x, xy;	// at.x, at.xy
		} c[] = {
			{ "at.x*,!at.x", false, true },
			{ "!at.x,at.x*", false, true },
			{ "at.x,!at.x*", true, false },
			{ "!at.x*,at.x", true, false },
			{ "at.x,!at.x", false, false },
		};
		for (size_t i = 0; i < sizeof(c) / sizeof(c[0]); i++) {
			NewsgroupFilter f(c[i].rules);
			if ((f.matches("at.x") > 0) == c[i].x
			    && (f.matches("at.xy") > 0) == c[i].xy
			    && (matchgroup(c[i].rules, "at.x") > 0) == c[i].x
			    && (matchgroup(c[i].rules, "at.xy") > 0) == c[i].xy) {
				cout << "+" << flush;
			} else {
				cout << "-" << flush;
				ef++;
			}
		}
		// a login's rights are added: at.x stays
		NewsgroupFilter entry("at.x");
		entry |= NewsgroupFilter("*,!at.x*");
		bool ok = entry.matches("at.x") > 0 && entry.matches("at.xy") <= 0;
		ef += !ok;
		cout << (ok ? "+" : "-") << endl;
	}

	// Malformed wildmat patterns read past their end (seen with ASan on
	// exact-size buffers, as std::string::c_str() gives): they must not
	// match, and must not read beyond the NUL.
	cout << "malformed wildmats: " << flush;
	{
		static const char *bad[] = { "a[b-", "a[^", "[", "a[", "*[^",
			"[a-", "a\\", "\\", "[\\", 0 };
		static const char *texts[] = { "abc", "Re: x", "a", "", 0 };
		for (int i = 0; bad[i]; i++) {
			size_t n = strlen(bad[i]) + 1;
			char *p = new char[n];
			memcpy(p, bad[i], n);
			for (int j = 0; texts[j]; j++) {
				size_t m = strlen(texts[j]) + 1;
				char *t = new char[m];
				memcpy(t, texts[j], m);
				if (wildmat(t, p)) {
					cout << "-" << flush;
					V(cout << " {" << bad[i] << "} matched {" << texts[j] << "} ");
					ef++;
				} else {
					cout << "+" << flush;
				}
				delete[] t;
			}
			delete[] p;
		}
		// well-formed patterns still work
		if (!wildmat("abc", "a[b-c]c") || !wildmat("a-c", "a[-]c")
		    || !wildmat("a]c", "a[]]c") || wildmat("abc", "a[^b]c")
		    || !wildmat("a*c", "a\\*c")) {
			cout << "-" << flush;
			ef++;
		}
		cout << endl;
	}

	// RFC 3977 4.2 wildmat lists: the last matching pattern decides
	cout << "wildmat lists: " << flush;
	{
		static const struct {
			const char *text, *list;
			int want;
		} t[] = {
			{ "comp.lang.c", "comp.*,alt.*", 1 },
			{ "alt.test", "comp.*,alt.*", 1 },
			{ "misc.test", "comp.*,alt.*", 0 },
			{ "comp.os.linux", "comp.*,!comp.os.*", 0 },
			{ "comp.lang.c", "comp.*,!comp.os.*", 1 },
			{ "comp.os.linux", "comp.*,!comp.os.*,comp.os.linux", 1 },
			{ "comp.os.linux", "comp.os.linux,!comp.*", 0 },
			{ "comp.lang.c", "!comp.*", 0 },
			{ "misc.test", "!comp.*", 0 },
			{ "a,b", "a\\,b", 1 },
			{ "a", "a\\,b", 0 },
			{ "comp.lang.c", "*", 1 },
			{ "comp.lang.c", "", 0 },
			{ "comp.lang.c", ",comp.*", 1 },
			{ "comp.lang.c", "comp.*,", 1 },
			{ 0, 0, 0 }
		};
		for (int i = 0; t[i].text; i++) {
			if (wildmat_list(t[i].text, t[i].list) != t[i].want) {
				cout << "-" << flush;
				V(cout << " {" << t[i].list << "} on {" << t[i].text << "} ");
				ef++;
			} else {
				cout << "+" << flush;
			}
		}
		cout << endl;
	}

	// a filter with a wildmat keeps it when copied
	cout << "filter copy: " << flush;
	{
		NewsgroupFilter f("*");
		f.setWildmat("comp.*,!comp.os.*");
		NewsgroupFilter g(f);
		NewsgroupFilter h;
		h = f;
		if (g.matches("alt.test") > 0 || h.matches("alt.test") > 0 ||
		    g.matches("comp.os.linux") > 0 || h.matches("comp.os.linux") > 0 ||
		    g.matches("comp.lang.c") <= 0 || h.matches("comp.lang.c") <= 0) {
			cout << "-" << flush;
			ef++;
		} else {
			cout << "+" << flush;
		}
		cout << endl;
	}

	if (ef == 0) {
		cout << "cNewsgroupFilter: all tests succeeded\n";
		exit(0);
	} else {
		cout << "cNewsgroupFilter: " << ef << " failures\n";
		exit(-1);
	}
}
