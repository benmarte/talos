
(function(){
  var KEY="talos-ui-theme",root=document.documentElement;
  function set(t){
    if(t)root.setAttribute("data-theme",t);else root.removeAttribute("data-theme");
    document.querySelectorAll("#ui-themes button").forEach(function(b){b.classList.toggle("on",b.dataset.t===t);});
    try{localStorage.setItem(KEY,t);}catch(e){}
  }
  document.querySelectorAll("#ui-themes button").forEach(function(b){
    b.addEventListener("click",function(){set(b.dataset.t);});});
  var saved="";try{saved=localStorage.getItem(KEY)||"";}catch(e){}
  set(saved);
  var toastT;
  window.uiToast=function(html){
    var t=document.getElementById("toast");
    if(!t){t=document.createElement("div");t.id="toast";t.setAttribute("role","status");document.body.appendChild(t);}
    t.innerHTML=html;t.classList.add("show");clearTimeout(toastT);
    toastT=setTimeout(function(){t.classList.remove("show");},3200);
  };
  document.addEventListener("click",function(e){
    var b=e.target.closest&&e.target.closest("button.release-dismiss");
    if(!b)return;
    var n=b.closest(".release-notice");
    fetch("/release/dismiss",{method:"POST",headers:{"Content-Type":"application/json","X-CSRF-Token":document.body.dataset.csrf||""},
      body:JSON.stringify({release:n.dataset.release}),redirect:"manual",signal:AbortSignal.timeout(10000)})
      .then(function(r){if(r.ok)n.remove();}).catch(function(){});
  });
})();
