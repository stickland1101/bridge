import unittest, sys; sys.path.insert(0,'scripts')
from accesskey import NodeCreds, mask
class T(unittest.TestCase):
 def test_plan_overlap(self):
  c=NodeCreds(); k1=c.issue('n1'); g=c.auth('n1',k1); k2=c.rotate('n1',mode='plan',now=0,window=100)
  self.assertTrue(c.auth('n1',k2)); self.assertIsNone(c.auth('n1',k1,new_conn=True)); self.assertFalse(c.stale(g))
 def test_compromise(self):
  c=NodeCreds(); k1=c.issue('n1'); g=c.auth('n1',k1); c.rotate('n1',mode='compromise',now=0)
  self.assertTrue(c.stale(g)); self.assertIsNone(c.auth('n1',k1))
 def test_hash_only_mask_audit(self):
  c=NodeCreds(); k=c.issue('n1'); self.assertNotIn(k,str(c.store)); self.assertNotIn(k,mask(k)); self.assertNotIn(k,str(c.audit))
 def test_cas_conflict(self):
  c=NodeCreds(); c.issue('n1'); self.assertIsNone(c.rotate('n1',mode='plan',now=0,expect_gen=99))
 def test_fail_closed(self):
  c=NodeCreds(); k=c.issue('n1'); c.reload_failed(since=0); self.assertIsNone(c.auth('n1',k,now=1000))
 def test_epoch_persist(self):
  c=NodeCreds(); k1=c.issue('n1'); c.rotate('n1',mode='compromise',now=0); c2=NodeCreds.restore(c.dump()); self.assertIsNone(c2.auth('n1',k1))
if __name__=='__main__': unittest.main()
