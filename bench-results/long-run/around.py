# around.py JOURNAL SYMBOL SEQ: the events around a seq, and the commands near it whose
# place no answer told. SYMBOL is the index, 0 to 19.
import json,sys
j,sym,seq=sys.argv[1],int(sys.argv[2]),int(sys.argv[3])
cm={};an={}
for l in open(j):
    r=json.loads(l)
    if r.get('c'): cm[r['c']['N']]=r['c']
    else: an[r['n']]=r
have={}
fl=[]
for n,a in an.items():
    c=cm[n]
    if c['Sym']!=sym: continue
    b=json.loads(a['b']); ev=b.get('events') or []
    for e in ev: have[e['seq']]=(e['type'],e['ts'],e['order_id'],c['Acct'],chr(c['Kind']),n,a['t'],e.get('price'),e.get('qty'),e.get('reason'))
    if not ev: fl.append((c['Sent'],a['a'],chr(c['Kind']),c['Acct'],c['OID'],c['Price'],c['Qty'],a['t'],a['s'],a['b'][:230]))
for s in range(seq-8,seq+9): print(s,have.get(s,'-- untold'))
ts=[have[s][1] for s in range(seq-8,seq+9) if s in have]
print('floats near:')
for f in sorted(fl):
    if f[1]>=min(ts)-3e7 and f[0]<=max(ts)+3e7: print(f)
