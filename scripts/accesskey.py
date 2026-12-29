import hashlib, hmac, secrets, base64, json
def _h(k): return hashlib.sha256(k.encode()).hexdigest()
def mask(k): return k[:3]+'…'+k[-4:]
class NodeCreds:
 def __init__(self): self.store={}; self.audit=[]; self._fail_since=None
 def issue(self,node):
  k='nk_'+base64.urlsafe_b64encode(secrets.token_bytes(32)).decode().rstrip('=')
  self.store[node]={'gen':1,'hash':_h(k),'prev':None,'deadline':None}
  self.audit.append({'node':node,'op':'issue','gen':1,'fp':_h(k)[:8]}); return k
 def auth(self,node,k,new_conn=False,now=None):
  if self._fail_since is not None and now is not None and now-self._fail_since>60: return None
  r=self.store.get(node)
  if not r or not k: return None
  if hmac.compare_digest(_h(k),r['hash']): return {'node':node,'gen':r['gen']}
  return None
 def stale(self,g):
  r=self.store[g['node']]; return g['gen']!=r['gen'] and g['gen']!=r.get('prev_gen')
 def rotate(self,node,mode,now,window=0,expect_gen=None):
  r=self.store[node]
  if expect_gen is not None and expect_gen!=r['gen']: return None
  k='nk_'+base64.urlsafe_b64encode(secrets.token_bytes(32)).decode().rstrip('=')
  r['prev_gen']=r['gen'] if mode=='plan' else None; r['deadline']=now+window if mode=='plan' else None
  r['gen']+=1; r['hash']=_h(k)
  self.audit.append({'node':node,'op':'rotate','mode':mode,'gen':r['gen'],'fp':_h(k)[:8]}); return k
 def reload_failed(self,since): self._fail_since=since
 def dump(self): return json.dumps({'store':self.store,'audit':self.audit})
 @classmethod
 def restore(cls,s):
  c=cls(); d=json.loads(s); c.store=d['store']; c.audit=d['audit']; return c
