package settings

import (
 "fmt"
 "maps"
)

// Links returns only this server's session-scoped associations.
func (s *Store) Links() map[string]string {
 s.linkMu.Lock();defer s.linkMu.Unlock()
 return maps.Clone(s.links)
}

// LinkedFile returns a single association without copying the picker list.
func (s *Store) LinkedFile(slug string)string{
 s.linkMu.Lock();defer s.linkMu.Unlock()
 return s.links[slug]
}

// PickerLocation resolves a name by the same rules as Save, not a path
// supplied by a browser. The header counts only this layer's own keys.
func (s *Store) PickerLocation(slug string)(path,keys string){
 if slug=="" {return s.globalPath,""}
 p:=s.resolve(slug);if p==nil{return "",""}
 layer,base,_,ok:=s.layer(p.Path,p)
 if ok&&base==""{return p.Path,"no file yet"}
 n:=countKeys(layer)
 if n==1{return p.Path,"1 key set"}
 return p.Path,fmt.Sprintf("%d keys set",n)
}
