
(function(){
  var MENUS="details.dd,details.picker,details.menu,details.mc-menu";
  document.addEventListener("click",function(ev){
    var close=ev.target.closest&&ev.target.closest("[data-menu-close]");
    document.querySelectorAll(MENUS).forEach(function(d){
      if(d.open&&(!d.contains(ev.target)||close))d.open=false;
    });
  });
})();
