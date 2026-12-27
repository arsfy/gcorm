package pgsql

// FunctionIssue is shared by live introspection and deployment guards. Bind
// pg_proc as p and pg_language as l. Only attributes the schema can preserve
// may be overwritten by CREATE OR REPLACE FUNCTION.
const FunctionIssue = `CASE WHEN EXISTS(SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid='pg_catalog.pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e') THEN 'extension member'
      WHEN p.prosecdef THEN 'SECURITY DEFINER'
      WHEN p.proconfig IS NOT NULL THEN 'custom SET configuration'
      WHEN p.prokind<>'f' OR p.proretset OR p.proargmodes IS NOT NULL OR p.pronargdefaults<>0 OR p.provariadic<>0 THEN 'unsupported function signature'
      WHEN p.provolatile NOT IN ('v','s','i') OR p.proparallel<>'u' OR p.proisstrict OR p.proleakproof OR p.procost<>100 OR p.prosupport<>0 THEN 'unsupported execution attributes'
      WHEN l.lanname NOT IN ('sql','plpgsql') OR p.prosrc='' THEN 'unsupported language'
      ELSE '' END`

// PrivateTriggerFunction identifies a legacy inline trigger helper. These
// functions pin the search path captured by SET search_path FROM CURRENT.
const PrivateTriggerFunction = `p.prokind='f' AND p.pronargs=0 AND p.prorettype='pg_catalog.trigger'::regtype
 AND NOT p.proretset AND NOT p.prosecdef AND NOT p.proleakproof AND p.provolatile='v'
 AND p.proparallel='u' AND NOT p.proisstrict AND p.procost=100 AND p.prosupport=0
 AND l.lanname='plpgsql' AND cardinality(p.proconfig)=1 AND starts_with(p.proconfig[1], 'search_path=')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid='pg_catalog.pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e')`
